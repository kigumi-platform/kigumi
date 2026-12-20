package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

const configShowUsage = `usage: kigumi config show [-c kigumi.yml] [--origin]

Prints the config as kigumi runs with it: the file, the KIGUMI__ variables
of the environment over it, and the defaults. Values of keys named like
secrets, of plugins' env, and those read from a _FILE variable's file are
<redacted>. With --origin, each value is commented with where it came from.
`

// configCmd runs kigumi config.
func configCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "show" {
		return configShow(args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, configShowUsage)
		return 0
	}
	fmt.Fprint(stderr, configShowUsage)
	return 2
}

func configShow(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config show", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	origin := flags.Bool("origin", false, "comment each value with where it came from: a line of the file, a variable, or the default")
	if code, ok := parse(flags, args, configShowUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	if flags.NArg() > 0 {
		fmt.Fprint(stderr, configShowUsage)
		return 2
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	out, err := cfg.Show(*origin)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	stdout.Write(out)
	return 0
}

// loadConfig loads the config at path, with the environment's KIGUMI__
// variables over it. When there is no file at path and such variables
// are set, they alone are the config, as in a container with no file;
// an error then says the file was missing, so a config mounted in the
// wrong place does not go unnoticed.
func loadConfig(path string) (*config.Config, error) {
	environ := os.Environ()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) && config.HasEnv(environ) {
		cfg, err := config.LoadEnv("", environ)
		if err != nil {
			return nil, fmt.Errorf("no config file at %s, so the %s variables alone are the config:\n%w", path, config.EnvPrefix, err)
		}
		return cfg, nil
	}
	return config.LoadEnv(path, environ)
}
