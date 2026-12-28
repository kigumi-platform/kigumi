package config

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi/internal/database"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	"kigumi.sadman.xyz/kigumi/spec"
)

const (
	maxNavLabel = 40
	maxTitle    = 60
)

// navIcon is a nav icon's name, as the shell knows its icons.
var navIcon = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Picker names and ids are picker.v1's picker ids; parameter names are its
// parameter names. q and limit are the contract's own.
var (
	pickerID    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	pickerParam = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,31}$`)
)

const (
	maxPickerValue  = 256
	maxPickerValues = 50
)

// FieldError is one problem found in the config.
type FieldError struct {
	Path string // e.g. "plugins[1].mount"; empty for a decode error
	Line int
	Msg  string
	Env  string // the KIGUMI__ variable that set the field, when one did
}

// Errors is a list of FieldErrors and implements error.
type Errors []FieldError

func (e Errors) Error() string {
	lines := make([]string, len(e))
	for i, fe := range e {
		switch {
		case fe.Env != "" && fe.Path == "":
			lines[i] = fmt.Sprintf("%s: %s", fe.Env, fe.Msg)
			continue
		case fe.Env != "":
			lines[i] = fmt.Sprintf("%s: %s: %s", fe.Env, fe.Path, fe.Msg)
			continue
		case fe.Line == 0 && fe.Path == "":
			lines[i] = "environment: " + fe.Msg
			continue
		case fe.Line == 0:
			// No line: the config is the environment alone.
			lines[i] = fmt.Sprintf("%s: %s", fe.Path, fe.Msg)
			continue
		}
		if fe.Path == "" {
			lines[i] = fmt.Sprintf("line %d: %s", fe.Line, fe.Msg)
			continue
		}
		lines[i] = fmt.Sprintf("line %d: %s: %s", fe.Line, fe.Path, fe.Msg)
	}
	return strings.Join(lines, "\n")
}

// Bounds of server.rateLimit.
const (
	maxPerMinute = 1_000_000
	maxBurst     = 100_000
)

func (c *Config) validate() Errors {
	var errs Errors
	add := func(path string, fallback int, format string, args ...any) {
		errs = append(errs, FieldError{Path: path, Line: c.line(path, fallback), Msg: fmt.Sprintf(format, args...)})
	}

	if c.APIVersion != Version {
		add("apiVersion", 1, "must be %q, got %q", Version, c.APIVersion)
	}
	if err := spec.CheckTimezone(c.Timezone); err != nil {
		add("timezone", 1, "%v", err)
	}
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		add("server.listen", c.line("server", 1), "invalid listen address: %v", err)
	}
	if l := c.Telemetry.Metrics.Listen; l != "" {
		if _, _, err := net.SplitHostPort(l); err != nil {
			add("telemetry.metrics.listen", c.line("server", 1), "invalid listen address: %v", err)
		} else if l == c.Server.Listen {
			add("telemetry.metrics.listen", c.line("server", 1), "must differ from server.listen")
		}
	}
	switch c.Server.ContractCheck {
	case ContractOff, ContractWarn, ContractEnforce:
	default:
		add("server.contractCheck", c.line("server", 1), "must be off, warn or enforce, got %q", c.Server.ContractCheck)
	}
	for key, l := range map[string]Limit{"user": c.Server.RateLimit.User, "anonymous": c.Server.RateLimit.Anonymous, "webhook": c.Server.RateLimit.Webhook} {
		path := "server.rateLimit." + key
		if n, burst := l.Rate(); n < 0 || n > maxPerMinute {
			add(path+".perMinute", c.line("server", 1), "must be 0 (no limit) to %d, got %d", maxPerMinute, n)
		} else if burst < 0 || burst > maxBurst {
			add(path+".burst", c.line("server", 1), "must be 1 to %d, got %d", maxBurst, burst)
		}
	}
	if d, err := time.ParseDuration(c.Server.Events.Retention); err != nil || d < time.Minute || d > 24*time.Hour {
		add("server.events.retention", c.line("server", 1), "must be a Go duration of 1m to 24h, such as 15m, got %q", c.Server.Events.Retention)
	}
	if n := c.Server.Events.MaxEvents; n < 1000 || n > 10_000_000 {
		add("server.events.maxEvents", c.line("server", 1), "must be 1000 to 10000000, got %d", n)
	}
	if n, burst := c.Server.Events.PublishRate.Rate(); n < 0 || n > maxPerMinute {
		add("server.events.publishRate.perMinute", c.line("server", 1), "must be 0 (no limit) to %d, got %d", maxPerMinute, n)
	} else if n > 0 && (burst < 500 || burst > maxBurst) {
		add("server.events.publishRate.burst", c.line("server", 1), "must be 500 (a whole publish) to %d, got %d", maxBurst, burst)
	}
	for i, p := range c.Server.TrustedProxies {
		if _, err := parseProxy(p); err != nil {
			add(fmt.Sprintf("server.trustedProxies[%d]", i), c.line("server", 1), "want an address or CIDR range, such as 10.0.0.0/8, got %q", p)
		}
	}
	endpoints := map[string]string{"telemetry.endpoint": c.Telemetry.Endpoint, "telemetry.tracing.endpoint": c.Telemetry.Tracing.Endpoint}
	if o := c.Telemetry.Log.OTLP; o != nil {
		endpoints["telemetry.log.otlp.endpoint"] = o.Endpoint
	}
	if o := c.Telemetry.Metrics.OTLP; o != nil {
		endpoints["telemetry.metrics.otlp.endpoint"] = o.Endpoint
		if d, err := time.ParseDuration(o.Interval); o.Interval != "" && (err != nil || d < 10*time.Second || d > time.Hour) {
			add("telemetry.metrics.otlp.interval", c.line("telemetry.metrics.otlp.interval", c.line("telemetry", 1)), "must be a Go duration of 10s to 1h, got %q", o.Interval)
		}
	}
	if b := c.Telemetry.Browser; b != nil {
		endpoints["telemetry.browser.endpoint"] = b.Endpoint
	}
	for _, path := range slices.Sorted(maps.Keys(endpoints)) {
		if e := endpoints[path]; e != "" {
			if u, err := url.Parse(e); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
				add(path, c.line(path, c.line("telemetry", 1)), "must be the collector's http(s) base URL, such as http://otel-collector:4318, got %q", e)
			}
		}
	}
	if b := c.Telemetry.Browser; b != nil {
		if r := b.Ratio(); !(r >= 0 && r <= 1) {
			add("telemetry.browser.sampleRatio", c.line("telemetry.browser", c.line("telemetry", 1)), "must be 0 to 1, got %v", r)
		}
		if n, burst := b.Rate.Rate(); n < 0 || n > maxPerMinute {
			add("telemetry.browser.rate.perMinute", c.line("telemetry.browser", c.line("telemetry", 1)), "must be 0 (no limit) to %d, got %d", maxPerMinute, n)
		} else if n > 0 && (burst < 1 || burst > maxBurst) {
			add("telemetry.browser.rate.burst", c.line("telemetry.browser", c.line("telemetry", 1)), "must be 1 to %d, got %d", maxBurst, burst)
		}
	}
	if r := c.Telemetry.Tracing.Ratio(); !(r >= 0 && r <= 1) {
		add("telemetry.tracing.sampleRatio", c.line("telemetry", 1), "must be 0 to 1, got %v", r)
	}
	if !ValidLogLevel(c.Telemetry.Log.Level) {
		add("telemetry.log.level", c.line("telemetry.log", 1), "must be debug, info, warn or error, got %q", c.Telemetry.Log.Level)
	}
	if c.Telemetry.Log.Format != LogJSON && c.Telemetry.Log.Format != LogText {
		add("telemetry.log.format", c.line("telemetry.log", 1), "must be json or text, got %q", c.Telemetry.Log.Format)
	}
	if c.Telemetry.Log.Schema != SchemaOTel && c.Telemetry.Log.Schema != SchemaECS {
		add("telemetry.log.schema", c.line("telemetry.log", 1), "must be otel or ecs, got %q", c.Telemetry.Log.Schema)
	}
	errs = append(errs, c.validateLogFiles()...)
	errs = append(errs, c.validateAudit()...)
	switch {
	case c.Auth.UnknownUsers != "deny" && c.Auth.UnknownUsers != "claims":
		add("auth.unknownUsers", c.line("auth", 1), "must be deny or claims, got %q", c.Auth.UnknownUsers)
	case c.Auth.UnknownUsers == "claims" && c.Auth.Users != "catalog":
		add("auth.unknownUsers", c.line("auth", 1), "claims is for users: catalog; with users: auth every user comes from the auth plugin already")
	}
	if d := c.Permissions.Delegation; d != DelegationAll && d != DelegationDeclared {
		add("permissions.delegation", c.line("permissions", 1), "must be %s or %s, got %q", DelegationAll, DelegationDeclared, d)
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
	if v, err := time.ParseDuration(c.Auth.Sessions.RecentSignIn); err != nil || v < time.Minute || v > 24*time.Hour {
		add("auth.sessions.recentSignIn", c.line("auth", 1), "must be a Go duration of 1m to 24h, such as 15m, got %q", c.Auth.Sessions.RecentSignIn)
	}
	if n := c.Auth.Sessions.MaxPerUser; n < 1 || n > 1000 {
		add("auth.sessions.maxPerUser", c.line("auth", 1), "must be 1 to 1000, got %d", n)
	}
	cr := c.Auth.Credentials
	maxIdle, idleErr := time.ParseDuration(cr.OwnerMaxIdle)
	if idleErr != nil || maxIdle != 0 && maxIdle < time.Hour {
		add("auth.credentials.ownerMaxIdle", c.line("auth", 1), "must be 0 (never) or a Go duration of at least 1h, such as 720h, got %q", cr.OwnerMaxIdle)
	}
	refresh, err := time.ParseDuration(cr.OwnerRefresh)
	switch {
	case err != nil || refresh < time.Minute:
		add("auth.credentials.ownerRefresh", c.line("auth", 1), "must be a Go duration of at least 1m, such as 1h, got %q", cr.OwnerRefresh)
	case idleErr == nil && maxIdle != 0 && refresh > maxIdle:
		add("auth.credentials.ownerRefresh", c.line("auth", 1), "must not be longer than ownerMaxIdle")
	}
	if d := c.Database; d != nil {
		at := c.line("database", 1)
		if p := database.CheckURL(d.URL); p != "" {
			add("database.url", at, "%s", p)
		}
		if d.KeyFile == "" {
			add("database.keyFile", at, "is required: a file with the key plugins' passwords are derived from, such as from openssl rand -base64 48")
		}
		if !DatabaseRolePrefix.MatchString(d.RolePrefix) {
			add("database.rolePrefix", at, "must match %s", DatabaseRolePrefix)
		}
		if d.Migrate != DatabaseMigrateAuto && d.Migrate != DatabaseMigrateManual {
			add("database.migrate", at, "must be %s or %s, got %q", DatabaseMigrateAuto, DatabaseMigrateManual, d.Migrate)
		}
		if d.MaxConnections < 1 || d.MaxConnections > 1000 {
			add("database.maxConnections", at, "must be 1 to 1000, got %d", d.MaxConnections)
		}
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
		switch {
		case p.URL != "" && p.Token == "" && p.TokenFile == "":
			add(field("token"), p.Line, "token or tokenFile is required for external plugins")
		case p.Token != "" && p.TokenFile != "":
			add(field("tokenFile"), p.Line, "not with token: one or the other")
		}
		if p.Token != "" && p.URL == "" {
			add(field("token"), p.Line, "token is only allowed with url")
		}
		if p.TokenFile != "" && p.URL == "" {
			add(field("tokenFile"), p.Line, "tokenFile is only allowed with url")
		}
		for _, c := range slices.Sorted(maps.Keys(p.Delegation)) {
			if !naming.Capability.MatchString(c) {
				add(field("delegation"), p.Line, "%q is not a capability, such as catalog.v1", c)
			}
			for _, perm := range p.Delegation[c] {
				if !naming.DeclaredPermission.MatchString(perm) {
					add(field("delegation."+c), p.Line, "%q is not a permission, such as catalog.entity.read", perm)
				}
			}
		}
		if d := p.Database; d != nil {
			if d.URLFile != "" && p.Run == "" {
				add(field("database.urlFile"), p.Line, "is for managed plugins (run): give an external plugin KIGUMI_DATABASE_URL_FILE where it runs")
			}
			if d.MaxConnections < 0 || d.MaxConnections > 1000 {
				add(field("database.maxConnections"), p.Line, "must be 1 to 1000, got %d", d.MaxConnections)
			}
		}
		if d := p.Dev; d != nil {
			switch {
			case p.Run == "":
				add(field("dev"), p.Line, "is for managed plugins (run): kigumi dev does not restart an external one")
			case d.Dir == "":
				add(field("dev.dir"), p.Line, "is required with dev: the folder of the plugin's source")
			}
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
		if p.ServiceAccount != "" {
			if _, err := ServiceAccountRef(p.ServiceAccount); err != nil {
				add(field("serviceAccount"), p.Line, "must name a service account, such as deploy-bot or serviceaccount:default/deploy-bot: %v", err)
			}
		}
		if id := p.Identity; id != nil && !IdentityPrefix.MatchString(id.Prefix) {
			add(field("identity.prefix"), p.Line, "must match %s", IdentityPrefix)
		}
		if l := p.TelemetryLog(); l != nil {
			switch {
			case p.Run == "":
				add(field("telemetry.log"), p.Line, "is for managed plugins (run): an external plugin's logging is its own")
			case !ValidLogLevel(l.Level):
				add(field("telemetry.log.level"), p.Line, "must be debug, info, warn or error, got %q", l.Level)
			}
		}
		if m := p.TelemetryMetrics(); m != nil && (m.MaxSeries < 0 || m.MaxSeries > MaxPluginSeries) {
			add(field("telemetry.metrics.maxSeries"), p.Line, "must be 1 to %d, got %d", MaxPluginSeries, m.MaxSeries)
		}
		if tr := p.TelemetryTracing(); tr != nil {
			switch {
			case p.Run == "":
				add(field("telemetry.tracing"), p.Line, "is for managed plugins (run): an external plugin's tracing is set where it runs")
			case tr.SampleRatio != nil && (*tr.SampleRatio < 0 || *tr.SampleRatio > 1):
				add(field("telemetry.tracing.sampleRatio"), p.Line, "must be 0 to 1, got %v", *tr.SampleRatio)
			}
		}
		if len(p.Env) > 0 && p.Run == "" {
			add(field("env"), p.Line, "is for managed plugins (run): an external plugin's environment is set where it runs")
		}
		for _, k := range slices.Sorted(maps.Keys(p.Env)) {
			switch {
			case !EnvName.MatchString(k):
				add(field("env."+k), p.Line, "must be a variable name matching %s", EnvName)
			case strings.HasPrefix(k, "KIGUMI_"):
				add(field("env."+k), p.Line, "is core's to set: KIGUMI_* variables connect the plugin to core")
			}
		}
		if p.Title != strings.TrimSpace(p.Title) || utf8.RuneCountInString(p.Title) > maxTitle {
			add(field("title"), p.Line, "must be at most %d characters, without spaces around it", maxTitle)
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
	errs = append(errs, c.validatePickers(names)...)
	return errs
}

// validatePickers checks the named pickers' shape; that each source's plugin
// provides picker.v1 is checked against its manifest when core starts.
func (c *Config) validatePickers(plugins map[string]bool) Errors {
	var errs Errors
	names := make([]string, 0, len(c.Pickers))
	for name := range c.Pickers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		p := c.Pickers[name]
		base := "pickers." + name
		add := func(path, format string, args ...any) {
			errs = append(errs, FieldError{Path: path, Line: c.line(path, p.Line), Msg: fmt.Sprintf(format, args...)})
		}
		if !pickerID.MatchString(name) {
			add(base, "a picker name must match %s", pickerID)
		}
		plugin, id, ok := strings.Cut(p.Source, "/")
		switch {
		case p.Source == "":
			add(base+".source", "source is required: the picker.v1 picker <plugin>/<id> that answers it")
		case !ok || !naming.PluginName.MatchString(plugin) || !pickerID.MatchString(id):
			add(base+".source", "must be <plugin>/<id>, such as catalog/entity, got %q", p.Source)
		case !plugins[plugin]:
			add(base+".source", "no plugin named %q is configured", plugin)
		}
		params := make([]string, 0, len(p.Params))
		for k := range p.Params {
			params = append(params, k)
		}
		slices.Sort(params)
		for _, k := range params {
			path := base + ".params." + k
			vs := p.Params[k]
			switch {
			case k == "q" || k == "limit":
				add(path, "%s is set by the page, not by a named picker", k)
			case !pickerParam.MatchString(k):
				add(path, "a parameter name must match %s", pickerParam)
			case len(vs) == 0 || len(vs) > maxPickerValues:
				add(path, "must have 1 to %d values", maxPickerValues)
			case slices.Contains(vs, ""):
				add(path, "values must not be empty")
			case slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, ",") }):
				add(path, "a value in a list must not contain a comma: list the values instead")
			case slices.ContainsFunc(vs, func(v string) bool { return len(v) > maxPickerValue }):
				add(path, "values must be at most %d bytes", maxPickerValue)
			}
		}
	}
	return errs
}

// Bounds of telemetry.log.file's rotation.
const (
	minLogSize  = 1 << 20   // 1MB
	maxLogSize  = 100 << 30 // 100GB
	maxLogFiles = 1000
)

func (c *Config) validateLogFiles() Errors {
	var errs Errors
	add := func(path, format string, args ...any) {
		errs = append(errs, FieldError{Path: path, Line: c.line(path, c.line("telemetry.log", 1)), Msg: fmt.Sprintf(format, args...)})
	}
	f, a := c.Telemetry.Log.File, c.Telemetry.Log.Access
	if f.Format != LogJSON && f.Format != LogText {
		add("telemetry.log.file.format", "must be json or text, got %q", f.Format)
	}
	if f.Schema != SchemaOTel && f.Schema != SchemaECS {
		add("telemetry.log.file.schema", "must be otel or ecs, got %q", f.Schema)
	}
	if n, err := parseSize(f.MaxSize); err != nil {
		add("telemetry.log.file.maxSize", "%v", err)
	} else if f.MaxSize != "" && (n < minLogSize || n > maxLogSize) {
		add("telemetry.log.file.maxSize", "must be 1MB to 100GB, got %s", f.MaxSize)
	}
	switch {
	case f.MaxSize == "" && f.MaxFiles != 0:
		add("telemetry.log.file.maxFiles", "needs maxSize: without it core never rotates the file")
	case f.MaxFiles < 0 || f.MaxFiles > maxLogFiles:
		add("telemetry.log.file.maxFiles", "must be 1 to %d, got %d", maxLogFiles, f.MaxFiles)
	}
	if f.Path == "" && a.File == "" && f.MaxSize != "" {
		add("telemetry.log.file.maxSize", "rotates telemetry.log.file.path and telemetry.log.access.file, and neither is set")
	}
	switch a.Mode {
	case AccessAll, AccessErrors, AccessOff:
	default:
		add("telemetry.log.access.mode", "must be all, errors or off, got %q", a.Mode)
	}
	if a.File != "" && a.File == f.Path {
		add("telemetry.log.access.file", "must differ from telemetry.log.file.path: the access lines go to one or the other")
	}
	if a.File != "" && a.Mode == AccessOff {
		add("telemetry.log.access.file", "is never written while telemetry.log.access.mode is off")
	}
	return errs
}

// instanceName is what audit.instance may be: a directory's name.
var instanceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// permissionName is what a permission is named like, as permission.v1's
// checks take it.
var permissionName = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)

func (c *Config) validateAudit() Errors {
	var errs Errors
	add := func(path, format string, args ...any) {
		errs = append(errs, FieldError{Path: path, Line: c.line(path, c.line("audit", 1)), Msg: fmt.Sprintf(format, args...)})
	}
	a := c.Audit
	if a.Instance != "" && !instanceName.MatchString(a.Instance) {
		add("audit.instance", "must be letters, digits, dots, dashes and underscores, as a host name, got %q", a.Instance)
	}
	switch a.OnFailure {
	case AuditRefuse, AuditContinue:
	default:
		add("audit.onFailure", "must be refuse or continue, got %q", a.OnFailure)
	}
	seg, err := parseSize(a.SegmentSize)
	if err != nil {
		add("audit.segmentSize", "%v", err)
	} else if seg < minLogSize || seg > maxLogSize {
		add("audit.segmentSize", "must be 1MB to 100GB, got %s", a.SegmentSize)
	}
	if n, err := parseSize(a.MaxSize); err != nil {
		add("audit.maxSize", "%v", err)
	} else if a.MaxSize != "" && n < 2*seg {
		add("audit.maxSize", "must be at least twice audit.segmentSize (%s), got %s", a.SegmentSize, a.MaxSize)
	}
	switch a.SourceIP {
	case AuditSourceFull, AuditSourceTruncated, AuditSourceOff:
	default:
		add("audit.sourceIp", "must be full, truncated or off, got %q", a.SourceIP)
	}
	for i, p := range a.SensitivePermissions {
		if !permissionName.MatchString(p) {
			add(fmt.Sprintf("audit.sensitivePermissions[%d]", i), "must be a permission such as core.plugins.restart, got %q", p)
		}
	}
	seen := map[string]bool{}
	for i, s := range a.Sinks {
		path := fmt.Sprintf("audit.sinks[%d]", i)
		switch {
		case s.Plugin == "":
			add(path+".plugin", "names the plugin, a provider of audit-sink.v1")
		case seen[s.Plugin]:
			add(path+".plugin", "%s is named twice", s.Plugin)
		case !slices.ContainsFunc(c.Plugins, func(p PluginRef) bool { return p.Name == s.Plugin }):
			add(path+".plugin", "%s is not one of plugins", s.Plugin)
		}
		seen[s.Plugin] = true
		if d, err := time.ParseDuration(s.MaxDelay); s.MaxDelay != "" && (err != nil || d < time.Minute || d > 24*time.Hour) {
			add(path+".maxDelay", "must be a duration from 1m to 24h, got %q", s.MaxDelay)
		}
		if d, err := time.ParseDuration(s.BatchWait); s.BatchWait != "" && (err != nil || d < 0 || d > 15*time.Minute) {
			add(path+".batchWait", "must be a duration up to 15m, got %q", s.BatchWait)
		}
		if md, bw := s.Durations(); md > 0 && bw >= md {
			add(path+".batchWait", "must be shorter than maxDelay (%s), got %s", s.MaxDelay, s.BatchWait)
		}
	}
	if e := a.Checkpoint.Every; e < 1 || e > 1000000 {
		add("audit.checkpoint.every", "must be 1 to 1000000, got %d", e)
	}
	if d, err := time.ParseDuration(a.Checkpoint.Interval); err != nil || d < 10*time.Second || d > 24*time.Hour {
		add("audit.checkpoint.interval", "must be a duration from 10s to 24h, got %q", a.Checkpoint.Interval)
	}
	if d := a.RetentionDays; d < 0 || d > 36500 {
		add("audit.retentionDays", "must be 1 to 36500 days, or unset to keep everything, got %d", d)
	}
	return errs
}
