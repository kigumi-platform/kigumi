package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

var (
	nameRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	capRe      = regexp.MustCompile(`^[a-z][a-z0-9-]*\.v[0-9]+$`)
	reservedPf = []string{"/api", "/_kigumi"}
)

// FieldError is one problem found in the config.
type FieldError struct {
	Path string // e.g. "plugins[1].mount"
	Line int
	Msg  string
}

// Errors is a list of FieldErrors and implements error.
type Errors []FieldError

func (e Errors) Error() string {
	lines := make([]string, len(e))
	for i, fe := range e {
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
		case !nameRe.MatchString(p.Name):
			add(field("name"), p.Line, "must match %s", nameRe)
		case names[p.Name]:
			add(field("name"), p.Line, "duplicate plugin name %q", p.Name)
		}
		names[p.Name] = true

		if (p.Run == "") == (p.URL == "") {
			add(base, p.Line, "exactly one of run or url is required")
		}
		if p.URL != "" {
			if u, err := url.Parse(p.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				add(field("url"), p.Line, "must be a valid http or https URL")
			}
		}
		if p.Token != "" && p.URL == "" {
			add(field("token"), p.Line, "token is only allowed with url")
		}
		if p.Mount != "" {
			if msg := checkMount(p.Mount); msg != "" {
				add(field("mount"), p.Line, "%s", msg)
			} else if mounts[p.Mount] {
				add(field("mount"), p.Line, "mount %q is used by another plugin", p.Mount)
			}
			mounts[p.Mount] = true
		}
		for j, r := range p.Requires {
			if !capRe.MatchString(r) {
				add(fmt.Sprintf("%s[%d]", field("requires"), j), p.Line, "must match %s", capRe)
			}
		}
	}
	return errs
}

func checkMount(m string) string {
	switch {
	case !strings.HasPrefix(m, "/"):
		return "must start with /"
	case m == "/":
		return "must not be /"
	case strings.HasSuffix(m, "/"):
		return "must not end with /"
	}
	for _, r := range reservedPf {
		if m == r || strings.HasPrefix(m, r+"/") {
			return fmt.Sprintf("must not be on or under reserved prefix %s", r)
		}
	}
	return ""
}
