package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/core"
)

const execUsage = `usage: kigumi plugin exec [-c kigumi.yml] PLUGIN COMMAND [ARGS...]

Runs a command of a plugin's own program, such as adding a user, with the
data directory and database kigumi.yml gives the plugin. What follows
PLUGIN goes to the program as it is:

  kigumi plugin exec auth-basic users add alice

It runs on core's machine, whether kigumi runs or not. For a plugin that
runs elsewhere, run its program there.
`

// execCmd runs kigumi plugin exec.
func execCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plugin exec", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	// Only what comes before PLUGIN is ours: -h after it is the program's.
	own := args
	for i, a := range args {
		if len(a) == 0 || a[0] != '-' {
			if i > 0 && slices.Contains([]string{"c", "config", "color"}, strings.TrimLeft(args[i-1], "-")) {
				continue
			}
			own = args[:i]
			break
		}
	}
	if code, ok := parse(flags, own, execUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	rest := args[len(own):]
	if len(rest) < 2 {
		fmt.Fprint(stderr, execUsage)
		return 2
	}
	cmd, err := pluginCommand(ctx, *path, rest[0], rest[1:])
	if err == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, bare(stdout), bare(stderr)
		if err = cmd.Run(); err == nil {
			return 0
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return exit.ExitCode() // it said why
		}
	}
	fmt.Fprintln(stderr, "error:", err)
	return 1
}

func pluginCommand(ctx context.Context, path, name string, args []string) (*exec.Cmd, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(cfg.Plugins, func(p config.PluginRef) bool { return p.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("no plugin %s in %s", name, path)
	}
	ref := cfg.Plugins[i]
	if ref.Run == "" {
		return nil, fmt.Errorf("%s runs elsewhere: run its program there", name)
	}
	return commandOf(ctx, cfg, ref, "", args)
}

// commandOf is ref's program with args, told where its records are: where
// kigumi.yml says, or for engine sqlite or postgres, in that one.
func commandOf(ctx context.Context, cfg *config.Config, ref config.PluginRef, engine string, args []string) (*exec.Cmd, error) {
	d, err := core.PluginDatabase(cfg, ref)
	if err != nil {
		return nil, err
	}
	if engine == "postgres" && d == nil {
		return nil, errors.New("kigumi.yml has no database setting: add it first")
	}
	env := maps.Clone(ref.Env)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, map[string]string{"KIGUMI_PLUGIN_NAME": ref.Name, "KIGUMI_DATA_DIR": filepath.Join(cfg.Server.DataDir, ref.Name)})
	if engine == "sqlite" {
		maps.Copy(env, map[string]string{"KIGUMI_DATABASE": "", "KIGUMI_DATABASE_URL": "", "KIGUMI_DATABASE_URL_FILE": ""})
	} else {
		maps.Copy(env, core.DatabaseEnv(d))
	}
	cmd := exec.CommandContext(ctx, ref.Run, args...)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}
