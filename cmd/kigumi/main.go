// Command kigumi is the kigumi core CLI.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/core"
	"kigumi.sadman.xyz/kigumi/internal/database"
	"kigumi.sadman.xyz/kigumi/internal/dev"
	"kigumi.sadman.xyz/kigumi/internal/logging"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/otlpexport"
)

const (
	defaultConfig = "kigumi.yml"
	defaultAddr   = "http://127.0.0.1:8080"
	httpGrace     = 10 * time.Second
	stopGrace     = 60 * time.Second // bounds stopping all plugins on shutdown
	// logExportGrace bounds sending the last log lines on shutdown.
	logExportGrace = 5 * time.Second
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage())
		return 2
	}
	switch args[0] {
	case "help":
		// kigumi help <command> is kigumi <command> --help.
		if len(args) > 1 {
			return run(append(slices.Clone(args[1:]), "--help"), stdout, stderr)
		}
		fmt.Fprint(stdout, usage())
		return 0
	case "-h", "-help", "--help":
		fmt.Fprint(stdout, usage())
		return 0
	case completeCommand:
		return complete(args[1:], stdout)
	}
	args = unalias(args)
	if c, rest := findCommand(args); c != nil {
		stdout, stderr = screens(stdout, stderr)
		return c.run(rest, stdout, stderr)
	}
	// A command's name alone, or with something it doesn't have.
	text, rest := groupUsage(args)
	if len(rest) > 0 && slices.Contains([]string{"help", "-h", "-help", "--help"}, rest[0]) && len(rest) < len(args) {
		fmt.Fprint(stdout, text)
		return 0
	}
	fmt.Fprint(stderr, text)
	return 2
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	fmt.Fprintf(stdout, "kigumi %s\n", version)
	return 0
}

// parseFlags parses args into fs, for a command that takes no arguments.
// ok is whether the command may proceed; when not, it ends with code.
func parseFlags(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (code int, ok bool) {
	if code, ok = parse(fs, args, "usage of kigumi "+fs.Name()+":\n", stdout, stderr); ok && fs.NArg() > 0 {
		fmt.Fprint(stderr, usage())
		return 2, false
	}
	return code, ok
}

// asksHelp says whether args ask for help (-h or --help) anywhere before
// "--", after a command's arguments too.
func asksHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "-help" || a == "--help" {
			return true
		}
	}
	return false
}

// parse parses args into fs, with flags before, between and after the
// other arguments, which are fs.Args() then; "--" ends the flags. Every
// command has --color. Help asked for (-h or --help), anywhere, is usage,
// then fs's flags, on stdout and ends the command with 0, so help asked
// after an argument never runs the command; a bad flag ends it with 2, the
// same on stderr.
func parse(fs *flag.FlagSet, args []string, usage string, stdout, stderr io.Writer) (code int, ok bool) {
	color := fs.String("color", colorModes[0], "use color: auto (on a terminal), always or never")
	if c, ok := stdout.(*flagCatcher); ok {
		c.flags = fs
		return 0, false
	}
	out, help := stderr, asksHelp(args)
	if help {
		out = stdout
	}
	fs.SetOutput(out)
	fs.Usage = func() {
		fmt.Fprint(out, usage)
		printFlags(fs, out)
	}
	if help {
		fs.Usage()
		return 0, false
	}
	var others []string
	for {
		if err := fs.Parse(args); err != nil {
			return 2, false
		}
		read := len(args) - fs.NArg()
		if fs.NArg() == 0 || read > 0 && args[read-1] == "--" {
			others = append(others, fs.Args()...)
			break
		}
		others, args = append(others, fs.Arg(0)), fs.Args()[1:]
	}
	fs.Parse(append([]string{"--"}, others...)) // so they are fs.Args()
	if !slices.Contains(colorModes, *color) {
		fmt.Fprintf(stderr, "error: --color is auto, always or never, not %q\n", *color)
		return 2, false
	}
	if s, ok := stdout.(*screen); ok {
		*s.mode = *color
	}
	return 0, true
}

// longFlag is a flag name of more than one letter in PrintDefaults' output.
var longFlag = regexp.MustCompile(`(?m)^  -([^-\s]{2,})`)

// printFlags prints fs's flags as PrintDefaults does, with long names
// written --name; flag accepts either form.
func printFlags(fs *flag.FlagSet, w io.Writer) {
	var b strings.Builder
	fs.SetOutput(&b)
	fs.PrintDefaults()
	fs.SetOutput(w)
	fmt.Fprint(w, longFlag.ReplaceAllString(b.String(), "  --$1"))
}

// configFlag defines --config, and -c for short, on fs.
func configFlag(fs *flag.FlagSet, value, help string) *string {
	p := fs.String("config", value, help)
	fs.StringVar(p, "c", value, "short for --config")
	return p
}

// serveFlags defines the flags of the commands that start core on fs.
func serveFlags(fs *flag.FlagSet) (path, logLevel *string) {
	return configFlag(fs, defaultConfig, "config file"),
		fs.String("log-level", "", "log level for this run: debug, info, warn or error (default: telemetry.log.level)")
}

func runCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	path, logLevel := serveFlags(fs)
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	return serve(ctx, *path, *logLevel, nil, stderr)
}

// serve boots the core and serves HTTP until ctx is done; for kigumi dev,
// d is what it was asked for.
func serve(ctx context.Context, path, logLevel string, d *devOptions, stderr io.Writer) int {
	if logLevel != "" && !config.ValidLogLevel(logLevel) {
		fmt.Fprintf(stderr, "error: --log-level must be debug, info, warn or error, got %q\n", logLevel)
		return 2
	}
	load := func() (*config.Config, error) {
		cfg, err := loadConfig(path)
		if err != nil {
			return nil, err
		}
		if logLevel != "" {
			cfg.Telemetry.Log.Level = logLevel
		}
		if d != nil {
			forDev(cfg)
		}
		return cfg, nil
	}
	cfg, err := load()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	level := config.LogLevel(cfg.Telemetry.Log.Level)
	floor := level
	for _, p := range cfg.Plugins {
		floor = min(floor, config.LogLevel(cfg.PluginLogLevel(p)))
	}
	tm := cfg.Telemetry
	if mo := tm.Metrics.OTLP; mo.On() {
		if err := otlpexport.CheckEndpoint("telemetry.metrics.otlp", config.OTLPURL(mo.Endpoint, tm.Endpoint, "/v1/metrics"), "METRICS", os.Getenv); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	var logExport *otlpexport.Logs
	var sinks []slog.Handler
	if lo := tm.Log.OTLP; lo.On() {
		url := config.OTLPURL(lo.Endpoint, tm.Endpoint, "/v1/logs")
		if err := otlpexport.CheckEndpoint("telemetry.log.otlp", url, "LOGS", os.Getenv); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		var err error
		if logExport, err = otlpexport.NewLogs(ctx, otlpexport.LogsOptions{URL: url, Version: version}); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		sinks = append(sinks, logExport.Handler())
	}
	lf := tm.Log.File
	logs, err := logging.Open(logging.Options{Stderr: bare(stderr), Format: tm.Log.Format, Schema: tm.Log.Schema, Level: level, Floor: floor,
		File:       logging.FileOptions{Path: lf.Path, Format: lf.Format, Schema: lf.Schema, MaxSize: lf.MaxSizeBytes(), MaxFiles: lf.MaxFiles},
		AccessFile: tm.Log.Access.File, Sinks: sinks})
	if err != nil {
		fmt.Fprintln(stderr, "error: log file:", err)
		return 1
	}
	defer logs.Close()
	logger := logs.Logger
	logExport.SetLogger(logger)
	if vars := cfg.EnvVariables(); cfg.FileLess() {
		logger.Info("no config file: the environment's variables are the config", "path", path, "variables", vars)
	} else if len(vars) > 0 {
		logger.Info("config: environment variables set keys over the file", "variables", vars)
	}
	// Last, so the lines of the shutdown are sent too.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), logExportGrace)
		defer cancel()
		if err := logExport.Shutdown(ctx); err != nil {
			fmt.Fprintln(stderr, "error: cannot send the last log lines:", err)
		}
	}()
	// kill -HUP opens the log files again, as after logrotate moved them.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
			}
			if err := logs.Reopen(); err != nil {
				logger.Error("cannot open the log files again", "error", err)
				continue
			}
			logger.Info("log files opened again")
		}
	}()
	var watcher *dev.Runner
	if d != nil {
		if watcher, err = d.prepare(ctx, path, cfg, load, logger, stderr); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if ctx.Err() != nil {
			return 0 // Ctrl-C during the first build
		}
	}
	c, err := core.New(cfg, logger)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	c.SetLogs(logs)
	c.SetLoader(load)
	c.SetLogExport(logExport)
	if d != nil {
		d.core = c
		c.SetDev(watcher.State)
	}
	// Listen before Start so a busy port fails fast and plugins can reach
	// core while they are configured; the handler answers 503 until ready.
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	c.SetListenAddr(ln.Addr())
	c.SetVersion(version)
	srv := &http.Server{Handler: c.Handler(), ReadHeaderTimeout: 10 * time.Second}
	srv.RegisterOnShutdown(c.CloseStreams) // else they hold Shutdown until httpGrace
	serveErr := make(chan error, 2)        // core's listener and the metrics one
	go func() { serveErr <- srv.Serve(ln) }()
	logger.Info("listening", "addr", ln.Addr().String())
	var msrv *http.Server
	if addr := cfg.Telemetry.Metrics.Listen; addr != "" {
		mln, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Fprintln(stderr, "error: telemetry.metrics.listen:", err)
			srv.Close()
			return 1
		}
		msrv = &http.Server{Handler: c.MetricsHandler(), ReadHeaderTimeout: 10 * time.Second}
		go func() { serveErr <- msrv.Serve(mln) }()
		logger.Info("serving metrics", "addr", mln.Addr().String())
	}

	if err := c.Start(ctx); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		sctx, cancel := context.WithTimeout(context.Background(), httpGrace)
		defer cancel()
		srv.Shutdown(sctx)
		return 1
	}
	logger.Info("ready")
	if watcher != nil {
		wctx, stop := context.WithCancel(ctx)
		watching := make(chan struct{})
		go func() { defer close(watching); watcher.Run(wctx) }()
		defer func() { stop(); <-watching }()
	}

	code := 0
	select {
	case <-ctx.Done():
		srv.SetKeepAlivesEnabled(false) // a proxy opens its next connection elsewhere
		c.Leave()
		logger.Info("shutting down")
	case err := <-serveErr:
		fmt.Fprintln(stderr, "error:", err)
		code = 1
	}
	sctx, cancel := context.WithTimeout(context.Background(), httpGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		fmt.Fprintln(stderr, "error: http shutdown:", err)
		code = 1
	}
	if msrv != nil {
		msrv.Shutdown(sctx)
	}
	pctx, pcancel := context.WithTimeout(context.Background(), stopGrace)
	defer pcancel()
	if err := c.Shutdown(pctx); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		code = 1
	}
	return code
}

// validate checks the config and, where each plugin's manifest is available
// (plugins[].manifest, or the plugin.yml next to a managed plugin's binary),
// its config, the manifests and the dependency graph. With --strict a plugin
// without one is an error. It never starts a process.
func validate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	path := configFlag(fs, defaultConfig, "config file")
	strict := fs.Bool("strict", false, "fail when a plugin's manifest is unavailable, so nothing goes unchecked (for CI)")
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	var problems []string
	var missing []string
	manifests := map[string]*manifest.Manifest{}
	for _, ref := range cfg.Plugins {
		file := ref.ManifestFile()
		if file == "" {
			missing = append(missing, ref.Name)
			continue
		}
		m, err := manifest.LoadFile(file)
		if errors.Is(err, os.ErrNotExist) && ref.Manifest == "" {
			missing = append(missing, ref.Name)
			continue
		}
		if err == nil {
			// The file is what the plugin prints with --manifest, under its
			// default name; core starts it under the configured one.
			m.Name = ref.Name
			err = m.Validate()
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("plugin %s: %v", ref.Name, err))
			continue
		}
		manifests[ref.Name] = m
	}
	problems = append(problems, core.Check(cfg, manifests)...)
	switch {
	case len(missing) > 0 && *strict:
		problems = append(problems, fmt.Sprintf("manifest unavailable for: %s (build managed plugins so plugin.yml is next to the binary; give external ones plugins[].manifest)", strings.Join(missing, ", ")))
	case len(missing) > 0 && len(problems) == 0:
		fmt.Fprintf(stdout, "note: graph not checked, manifest unavailable for: %s\n", strings.Join(missing, ", "))
	}
	if len(problems) == 0 && cfg.Permissions.Delegation == config.DelegationDeclared {
		for _, msg := range core.UndeclaredDelegation(cfg.Plugins, manifests) {
			fmt.Fprintln(stdout, "note:", msg)
		}
	}
	if len(problems) == 0 && cfg.Database != nil && database.Unverified(cfg.Database.URL) {
		fmt.Fprintln(stdout, "note: database.url does not check the server's certificate; use sslmode=verify-full in production")
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(stderr, "error:", p)
		}
		return 1
	}
	fmt.Fprintln(stdout, "ok")
	return 0
}

// resolveAddr returns the core base URL for the plugins commands: addr if
// set, else derived from the config's server.listen, else the default.
func resolveAddr(configPath string) (string, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return "", err
	}
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return "", err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

func plugins(ctx context.Context, sub string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin "+sub, flag.ContinueOnError)
	server := serverFlag(fs)
	path := configFlag(fs, "", "a config file to take the address from, for the kigumi it runs on this machine, ahead of a login (default without either "+defaultAddr+")")
	asJSON := fs.Bool("json", false, "print core's answer as JSON")
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	base, err := localServer(*server, *path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(base + "/_kigumi/plugins")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "error: core answered %s\n", resp.Status)
		return 1
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var states []struct {
		Name, Mount, Version, Status string
		Optional                     []string
	}
	if err == nil {
		err = json.Unmarshal(raw, &states)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error: decode response:", err)
		return 1
	}
	code := 0
	if sub == "health" {
		// Whether core can take traffic: a plugin beside sign-in, permissions
		// and the catalog must not have a probe take core down.
		h, err := client.Get(base + "/_kigumi/health")
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		h.Body.Close()
		if h.StatusCode != http.StatusOK {
			code = 1
		}
	}
	if *asJSON {
		stdout.Write(append(bytes.TrimSpace(raw), '\n'))
		return code
	}
	tw := newTable(stdout)
	if sub == "list" {
		tw.head("NAME\tMOUNT\tVERSION\tSTATUS\tOPTIONAL")
	}
	for _, s := range states {
		if sub == "list" {
			opt := "-"
			if len(s.Optional) > 0 {
				opt = strings.Join(s.Optional, ",")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.Mount, s.Version, stateText(stdout, s.Status), opt)
		} else {
			fmt.Fprintf(tw, "%s\t%s\n", s.Name, stateText(stdout, s.Status))
		}
	}
	tw.Flush()
	return code
}
