package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/netip"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/core"
	"kigumi.sadman.xyz/kigumi/internal/dev"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

const devUsage = `usage: kigumi dev [flags] [PLUGIN...]

Starts kigumi as kigumi run does, for writing plugins. When you save a
plugin's source, that plugin is built and restarted and open pages reload.
When it doesn't build, the version before runs on. When you save kigumi.yml,
it is applied as kigumi reload does.

It watches every plugin whose source it finds next to its program, or only
those you name. plugins[].dev in kigumi.yml says where source is and how to
build it. It only listens on this computer: use kigumi run in production.

flags:
`

// devOptions are what kigumi dev was asked for.
type devOptions struct {
	only []string
	core *core.Core // set once core is made
}

func devCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	path, logLevel := serveFlags(fs)
	if code, ok := parse(fs, args, devUsage, stdout, stderr); !ok {
		return code
	}
	return serve(ctx, *path, *logLevel, &devOptions{only: fs.Args()}, stderr)
}

// forDev is what kigumi dev changes of kigumi.yml: core listens on this
// computer only, since pages show what builds print, and logs for people.
func forDev(cfg *config.Config) {
	cfg.Server.Listen = loopback(cfg.Server.Listen)
	cfg.Telemetry.Log.Format = config.LogText
}

// loopback is listen, a valid address, on this computer only.
func loopback(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip, err := netip.ParseAddr(host); host == "localhost" || err == nil && ip.IsLoopback() {
		return listen
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// prepare builds what has to be before core starts.
func (d *devOptions) prepare(ctx context.Context, path string, cfg *config.Config, load func() (*config.Config, error), logger *slog.Logger, stderr io.Writer) (*dev.Runner, error) {
	r := dev.New(dev.Options{
		ConfigFile: path, Load: load, Only: d.only, Logger: logger, Out: stderr,
		Rebuilt: func(ctx context.Context, plugin string) error { return d.core.Rebuilt(ctx, plugin) },
		Reload:  func(ctx context.Context) (*server.Reload, error) { return d.core.Reload(ctx) },
	})
	return r, r.Prepare(ctx, cfg)
}
