package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi/internal/naming"
)

const maxNavLabel = 40

// navIcon is a nav icon's name, as the shell knows its icons.
var navIcon = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// FieldError is one problem found in the config.
type FieldError struct {
	Path string // e.g. "plugins[1].mount"; empty for a decode error
	Line int
	Msg  string
}

// Errors is a list of FieldErrors and implements error.
type Errors []FieldError

func (e Errors) Error() string {
	lines := make([]string, len(e))
	for i, fe := range e {
		if fe.Path == "" {
			lines[i] = fmt.Sprintf("line %d: %s", fe.Line, fe.Msg)
			continue
		}
		lines[i] = fmt.Sprintf("line %d: %s: %s", fe.Line, fe.Path, fe.Msg)
	}
	return strings.Join(lines, "\n")
}

func (c *Config) validate() Errors {
	var errs Errors
	add := func(path string, fallback int, format string, args ...any) {
		errs = append(errs, FieldError{Path: path, Line: c.line(path, fallback), Msg: fmt.Sprintf(format, args...)})
	}

	if c.APIVersion != "kigumi/v1" {
		add("apiVersion", 1, "must be %q, got %q", "kigumi/v1", c.APIVersion)
	}
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		add("server.listen", c.line("server", 1), "invalid listen address: %v", err)
	}
	switch c.Server.ContractCheck {
	case ContractOff, ContractWarn, ContractEnforce:
	default:
		add("server.contractCheck", c.line("server", 1), "must be off, warn or enforce, got %q", c.Server.ContractCheck)
	}
	if !ValidLogLevel(c.Log.Level) {
		add("log.level", c.line("log", 1), "must be debug, info, warn or error, got %q", c.Log.Level)
	}
	if c.Log.Format != LogJSON && c.Log.Format != LogText {
		add("log.format", c.line("log", 1), "must be json or text, got %q", c.Log.Format)
	}
	if c.Auth.Users != "auth" && c.Auth.Users != "catalog" {
		add("auth.users", c.line("auth", 1), "must be auth or catalog, got %q", c.Auth.Users)
	}
	for _, d := range []struct{ key, v string }{{"idleTimeout", c.Auth.Sessions.IdleTimeout}, {"maxAge", c.Auth.Sessions.MaxAge}} {
		if v, err := time.ParseDuration(d.v); err != nil || v < time.Minute {
			add("auth.sessions."+d.key, c.line("auth", 1), "must be a Go duration of at least 1m, such as 8h, got %q", d.v)
		}
	}
	if idle, maxAge := c.Auth.Sessions.Durations(); idle > maxAge {
		add("auth.sessions.idleTimeout", c.line("auth", 1), "must not be longer than maxAge")
	}
	if n := c.Auth.Sessions.MaxPerUser; n < 1 || n > 1000 {
		add("auth.sessions.maxPerUser", c.line("auth", 1), "must be 1 to 1000, got %d", n)
	}
	if len(c.Plugins) == 0 {
		add("plugins", 1, "at least one plugin is required")
	}

	names := map[string]bool{}
	mounts := map[string]bool{}
	for i, p := range c.Plugins {
		base := fmt.Sprintf("plugins[%d]", i)
		field := func(f string) string { return base + "." + f }

		switch {
		case p.Name == "":
			add(field("name"), p.Line, "name is required")
		case !naming.PluginName.MatchString(p.Name):
			add(field("name"), p.Line, "must match %s", naming.PluginName)
		case p.Name == naming.ReservedPluginName:
			add(field("name"), p.Line, "%q is reserved for core", p.Name)
		case names[p.Name]:
			add(field("name"), p.Line, "duplicate plugin name %q", p.Name)
		}
		names[p.Name] = true

		if (p.Run == "") == (p.URL == "") {
			add(base, p.Line, "exactly one of run or url is required")
		}
		if p.URL != "" {
			if u, err := url.Parse(p.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				add(field("url"), p.Line, "must be a valid http or https URL with a host")
			}
		}
		if p.URL != "" && p.Token == "" {
			add(field("token"), p.Line, "token is required for external plugins")
		}
		if p.Token != "" && p.URL == "" {
			add(field("token"), p.Line, "token is only allowed with url")
		}
		if p.Mount != "" {
			if msg := naming.CheckMount(p.Mount); msg != "" {
				add(field("mount"), p.Line, "%s", msg)
			} else if mounts[p.Mount] {
				add(field("mount"), p.Line, "mount %q is used by another plugin", p.Mount)
			}
			mounts[p.Mount] = true
		}
		if p.Isolation != IsolationKit && p.Isolation != IsolationFrame && p.Isolation != IsolationNative {
			add(field("isolation"), p.Line, "must be %s, %s or %s, got %q", IsolationKit, IsolationFrame, IsolationNative, p.Isolation)
		}
		if l := p.Log; l != nil {
			switch {
			case p.Run == "":
				add(field("log"), p.Line, "is for managed plugins (run): an external plugin's logging is its own")
			case !ValidLogLevel(l.Level):
				add(field("log.level"), p.Line, "must be debug, info, warn or error, got %q", l.Level)
			}
		}
		if n := p.Nav; n != nil {
			switch {
			case n.Hidden && (n.Label != "" || n.Icon != "" || n.Order != nil):
				add(field("nav"), p.Line, "hidden leaves the entry out: set label, icon and order, or hidden, not both")
			case n.Label != strings.TrimSpace(n.Label) || utf8.RuneCountInString(n.Label) > maxNavLabel:
				add(field("nav.label"), p.Line, "must be at most %d characters, without spaces around it", maxNavLabel)
			case n.Icon != "" && !navIcon.MatchString(n.Icon):
				add(field("nav.icon"), p.Line, "must match %s", navIcon)
			}
		}
		for j, r := range p.Requires {
			if !naming.Capability.MatchString(r) {
				add(fmt.Sprintf("%s[%d]", field("requires"), j), p.Line, "must match %s", naming.Capability)
			}
		}
	}
	return errs
}
