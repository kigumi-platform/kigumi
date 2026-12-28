// Package config loads and validates kigumi.yml.
package config

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

// Config is the parsed kigumi.yml.
type Config struct {
	APIVersion  string      `yaml:"apiVersion"`
	Server      Server      `yaml:"server"`
	Auth        Auth        `yaml:"auth"`
	Permissions Permissions `yaml:"permissions"`
	// Audit is core's audit trail.
	Audit     Audit     `yaml:"audit"`
	Telemetry Telemetry `yaml:"telemetry"`
	// Database is where plugins keep their records, nil for a SQLite file
	// each.
	Database *Database   `yaml:"database"`
	Plugins  []PluginRef `yaml:"plugins"`
	// Pickers are the named pickers pages ask for by role, such as user,
	// instead of naming the plugin that answers.
	Pickers map[string]Picker `yaml:"pickers"`
	// Timezone is the IANA zone (default UTC) of times core and plugins
	// write as text for people when no person's or group's zone applies,
	// such as in status messages. Machine fields stay UTC whatever it is.
	Timezone string `yaml:"timezone"`
	Dir      string `yaml:"-"` // directory of the config file
	// Hash is the SHA-256 of the file as read, before ${NAME} references
	// are filled in, and of the paths KIGUMI__ variables set, by the
	// variables' names, never their values; Sections, of each top-level
	// setting and each plugin (plugins.<name>), for the audit trail to say
	// what changed.
	Hash string `yaml:"-"`
	// SharedHash is Hash without the variables that set what each replica
	// of core has of its own (replicaOwn): replicas set up alike have the
	// same one.
	SharedHash string            `yaml:"-"`
	Sections   map[string]string `yaml:"-"`

	tree *yaml.Node            // the file with the environment over it, before defaults
	env  map[string]envSetting // the paths KIGUMI__ variables set
	refs map[string][]string   // the ${NAME}s each value used, by path
	// noFile is a config of the environment alone.
	noFile bool

	lines map[string]int // YAML path -> line of its key
}

// Database is the PostgreSQL database plugins keep their records in, each
// in a schema and with a login of its own.
type Database struct {
	// URL is the server and database, with no user or password.
	URL string `yaml:"url"`
	// KeyFile holds the key the plugins' passwords are derived from, the
	// same for every replica of core.
	KeyFile string `yaml:"keyFile"`
	// AdminURLFile holds the URL of a user that may make roles and
	// schemas, for core to make them itself; "" leaves it to kigumi db
	// setup.
	AdminURLFile string `yaml:"adminUrlFile"`
	// RolePrefix starts the name of every role and schema.
	RolePrefix string `yaml:"rolePrefix"`
	// Migrate is DatabaseMigrateAuto or DatabaseMigrateManual.
	Migrate string `yaml:"migrate"`
	// MaxConnections is the most connections each replica of a plugin opens.
	MaxConnections int `yaml:"maxConnections"`
}

// When plugins bring their schema up to date: as they start, or when
// kigumi db migrate is run.
const (
	DatabaseMigrateAuto   = "auto"
	DatabaseMigrateManual = "manual"
)

// DatabaseRolePrefix is what a role prefix may be.
var DatabaseRolePrefix = regexp.MustCompile(`^[a-z][a-z0-9_]{0,19}$`)

// PluginDev is how kigumi dev builds a plugin.
type PluginDev struct {
	// Dir is the folder of the plugin's source, watched for changes and
	// where Build runs; relative to the config file.
	Dir string `yaml:"dir"`
	// Build is the shell command that builds the plugin; "" for make build
	// or go build, whichever fits Dir, and nothing when neither does.
	Build string `yaml:"build"`
}

// PluginDatabase puts one plugin's records elsewhere.
type PluginDatabase struct {
	// URLFile holds the plugin's own PostgreSQL URL, user and password
	// included, such as on a server apart.
	URLFile string `yaml:"urlFile"`
	// MaxConnections is Database.MaxConnections for this plugin.
	MaxConnections int `yaml:"maxConnections"`
}

// Server holds core server settings.
type Server struct {
	Listen  string `yaml:"listen"`  // default ":8080"
	BaseURL string `yaml:"baseUrl"` // public URL, default "http://localhost" + port of Listen
	DataDir string `yaml:"dataDir"` // default "data"; relative paths resolve against the config directory
	// ContractCheck is how core holds plugins' answers to the contracts in
	// spec: ContractOff (default), ContractWarn or ContractEnforce.
	ContractCheck string `yaml:"contractCheck"`
	// RateLimit bounds how often users and browsers may call core.
	RateLimit RateLimit `yaml:"rateLimit"`
	// TrustedProxies are the addresses or CIDR ranges of the proxies in
	// front of core whose X-Forwarded-For it believes, to tell where a
	// request came from; none by default.
	TrustedProxies []string `yaml:"trustedProxies"`
	// Events sizes core's event hub.
	Events Events `yaml:"events"`
	// HideVersion keeps core's version from users, in /_kigumi/me and so
	// in the UI; admins with core.status.read still see it in
	// /_kigumi/status. Off by default: users who are not guests see it.
	HideVersion bool `yaml:"hideVersion"`
}

// Metrics guards /_kigumi/metrics, which names plugins, event types and
// how busy each is: on its own address, such as one only the scraper
// reaches, behind a bearer token, or both. With neither it is open to
// anyone, as before, and core warns.
type Metrics struct {
	// Listen is an address of its own, such as 127.0.0.1:9100, serving
	// /metrics and /_kigumi/metrics; core's listener then has no metrics.
	Listen string `yaml:"listen"`
	// TokenFile holds the bearer token a scraper must send; relative
	// paths resolve against the config directory.
	TokenFile string `yaml:"tokenFile"`
	// OTLP sends the metrics to an OpenTelemetry collector as well.
	OTLP *MetricsOTLP `yaml:"otlp"`
}

// Telemetry is what core tells of itself, and of its plugins: its logs,
// its metrics and its spans.
type Telemetry struct {
	// Endpoint is the OpenTelemetry collector's OTLP/HTTP base URL, such
	// as http://otel-collector:4318, for whichever of logs, metrics and
	// spans go there and do not name their own.
	Endpoint string `yaml:"endpoint"`
	// Log is where core's log lines go, and how they are written.
	Log Log `yaml:"log"`
	// Metrics says who may read core's Prometheus metrics.
	Metrics Metrics `yaml:"metrics"`
	// Tracing sends core's spans to an OpenTelemetry collector.
	Tracing Tracing `yaml:"tracing"`
	// Browser is what the UI's pages tell of themselves, through core.
	Browser *Browser `yaml:"browser"`
}

// Browser is real user monitoring: the UI's pages send their web vitals,
// script errors and, for a share of page loads, spans to core, which counts
// them as metrics and sends them on to an OpenTelemetry collector. It is on
// when set, unless Enabled is false.
type Browser struct {
	Enabled *bool `yaml:"enabled"`
	// Endpoint is the collector's OTLP/HTTP base URL the pages' spans and
	// logs go to, its /v1/traces and /v1/logs; telemetry.endpoint by
	// default, else OTEL_EXPORTER_OTLP_ENDPOINT. With none, core only
	// counts them.
	Endpoint string `yaml:"endpoint"`
	// SampleRatio is the share of page loads whose spans are sent, 0 to
	// 1; default 0.1. Web vitals and errors are sent for every page.
	SampleRatio *float64 `yaml:"sampleRatio"`
	// Guests says whether guests' pages send them too; by default only
	// signed-in users' do.
	Guests bool `yaml:"guests"`
	// Rate limits each user's sends; default 60 a minute.
	Rate Limit `yaml:"rate"`
}

// On reports whether pages send telemetry; a nil *Browser is off.
func (b *Browser) On() bool { return b != nil && (b.Enabled == nil || *b.Enabled) }

// DefaultBrowserSampleRatio is Browser.SampleRatio's default.
const DefaultBrowserSampleRatio = 0.1

// Ratio is SampleRatio, DefaultBrowserSampleRatio when unset.
func (b Browser) Ratio() float64 {
	if b.SampleRatio == nil {
		return DefaultBrowserSampleRatio
	}
	return *b.SampleRatio
}

// TracingConfig is Tracing with its endpoint telemetry.endpoint when it
// names none.
func (t Telemetry) TracingConfig() Tracing {
	tr := t.Tracing
	tr.Endpoint = cmp.Or(tr.Endpoint, t.Endpoint)
	return tr
}

// LogOTLP sends core's log lines, plugins' and the access lines included,
// to an OpenTelemetry collector over OTLP/HTTP, as well as to stderr and
// the files. It is on when set, unless Enabled is false.
type LogOTLP struct {
	Enabled *bool `yaml:"enabled"`
	// Endpoint is the collector's OTLP/HTTP base URL, the lines going to
	// its /v1/logs; telemetry.endpoint by default, else
	// OTEL_EXPORTER_OTLP_LOGS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT.
	Endpoint string `yaml:"endpoint"`
}

// On reports whether the lines are sent; a nil *LogOTLP is off.
func (o *LogOTLP) On() bool { return o != nil && (o.Enabled == nil || *o.Enabled) }

// MetricsOTLP sends core's metrics, plugins' included, to an OpenTelemetry
// collector over OTLP/HTTP every Interval, as well as serving them to
// scrapers. It is on when set, unless Enabled is false.
type MetricsOTLP struct {
	Enabled *bool `yaml:"enabled"`
	// Endpoint is the collector's OTLP/HTTP base URL, the metrics going
	// to its /v1/metrics; telemetry.endpoint by default, else
	// OTEL_EXPORTER_OTLP_METRICS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT.
	Endpoint string `yaml:"endpoint"`
	// Interval is how often they are sent, 10s to 1h; default 60s.
	Interval string `yaml:"interval"`
}

// On reports whether the metrics are sent; a nil *MetricsOTLP is off.
func (o *MetricsOTLP) On() bool { return o != nil && (o.Enabled == nil || *o.Enabled) }

// DefaultOTLPInterval is how often metrics are sent by default.
const DefaultOTLPInterval = time.Minute

// Every is Interval as a duration, DefaultOTLPInterval when unset.
func (o *MetricsOTLP) Every() time.Duration {
	if o == nil || o.Interval == "" {
		return DefaultOTLPInterval
	}
	d, _ := time.ParseDuration(o.Interval)
	return d
}

// OTLPURL is the URL a signal goes to: base, else shared, with path, such
// as /v1/logs; "" when neither is set, for the OTEL_EXPORTER_OTLP_*
// variables to say.
func OTLPURL(base, shared, path string) string {
	if b := cmp.Or(base, shared); b != "" {
		return strings.TrimRight(b, "/") + path
	}
	return ""
}

// Tracing sends a span for each request core serves and each call it
// makes to a plugin, over OTLP/HTTP. It is on when an endpoint is set,
// its own or telemetry.endpoint, or OTEL_EXPORTER_OTLP_ENDPOINT or
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is, unless Enabled is false.
type Tracing struct {
	// Enabled false keeps tracing off whatever endpoint is set, as when
	// telemetry.endpoint is there for logs or metrics alone.
	Enabled *bool `yaml:"enabled"`
	// Endpoint is the collector's OTLP/HTTP base URL, such as
	// http://otel-collector:4318; core sends to its /v1/traces.
	Endpoint string `yaml:"endpoint"`
	// SampleRatio is the share of new traces kept, 0 to 1; default 1. A
	// trace a plugin started keeps that plugin's choice.
	SampleRatio *float64 `yaml:"sampleRatio"`
	// TrustIncoming continues the traces callers send (traceparent), as
	// behind a gateway that traces; by default only plugins' are, and a
	// browser's or other caller's starts a new trace linked to it.
	TrustIncoming bool `yaml:"trustIncoming"`
}

// Ratio is SampleRatio, 1 when unset.
func (t Tracing) Ratio() float64 {
	if t.SampleRatio == nil {
		return 1
	}
	return *t.SampleRatio
}

// Events sizes core's event hub: the window of latest events watchers
// resume from, and how fast each plugin may publish.
type Events struct {
	// Retention is how long an event stays in the window; default 15m.
	Retention string `yaml:"retention"`
	// MaxEvents is the most events in the window; default 50000.
	MaxEvents int `yaml:"maxEvents"`
	// PublishRate limits each plugin's events; default 60000 a minute,
	// 10000 at once.
	PublishRate Limit `yaml:"publishRate"`
}

// RetentionDuration is Retention, which validate has checked.
func (e Events) RetentionDuration() time.Duration {
	d, _ := time.ParseDuration(e.Retention)
	return d
}

// Audit is core's audit trail: who did what, kept in a log on disk, each
// event chained to the one before and signed every so often.
type Audit struct {
	// Enabled turns the trail off when false; on by default.
	Enabled *bool `yaml:"enabled"`
	// Dir holds the log, one directory per instance; default
	// <dataDir>/audit. Relative paths resolve against the config
	// directory.
	Dir string `yaml:"dir"`
	// Instance names this core's chain among its replicas; default the
	// host name. Two cores must never share one.
	Instance string `yaml:"instance"`
	// OnFailure is what an action that must be recorded does when the log
	// cannot take its event: AuditRefuse (default) or AuditContinue.
	OnFailure string `yaml:"onFailure"`
	// SegmentSize starts a new file of the log past it; default 64MB.
	SegmentSize string `yaml:"segmentSize"`
	// MaxSize, when set, is the most the log may hold; past it, it takes
	// no events, as OnFailure says.
	MaxSize string `yaml:"maxSize"`
	// SigningKeyFile holds the Ed25519 key, PKCS #8 PEM, that signs the
	// checkpoints; default one core makes in Dir. Relative paths resolve
	// against the config directory.
	SigningKeyFile string `yaml:"signingKeyFile"`
	// Checkpoint says how often the log is signed.
	Checkpoint AuditCheckpoint `yaml:"checkpoint"`
	// RetentionDays, when set, deletes the log's oldest files once their
	// events are older, every sink has taken them and a checkpoint signs
	// them. Unset, the log keeps everything.
	RetentionDays int `yaml:"retentionDays"`
	// SourceIP is how much of a caller's address events hold:
	// AuditSourceFull (default), AuditSourceTruncated or AuditSourceOff,
	// which leaves out the user agent too.
	SourceIP string `yaml:"sourceIp"`
	// SensitivePermissions are permissions whose granted checks are
	// recorded too; every denial is. None by default.
	SensitivePermissions []string `yaml:"sensitivePermissions"`
	// Sinks are the plugins, providers of audit-sink.v1, that keep the
	// log somewhere else as well; core sends nothing to a provider not
	// named here. None by default.
	Sinks []AuditSink `yaml:"sinks"`
}

// AuditSink is a plugin core sends its audit log to.
type AuditSink struct {
	// Plugin names the plugin, which must provide audit-sink.v1.
	Plugin string `yaml:"plugin"`
	// MaxDelay, when set, is how long the sink may go without taking an
	// event: past it, actions that must be recorded are refused (with
	// onFailure refuse), as when the log cannot write.
	MaxDelay string `yaml:"maxDelay"`
	// BatchWait is how long core waits for more events before sending a
	// smaller batch; default 0, at once.
	BatchWait string `yaml:"batchWait"`
}

// Durations are MaxDelay and BatchWait, which validate has checked; 0 when
// unset.
func (s AuditSink) Durations() (maxDelay, batchWait time.Duration) {
	maxDelay, _ = time.ParseDuration(s.MaxDelay)
	batchWait, _ = time.ParseDuration(s.BatchWait)
	return maxDelay, batchWait
}

// Audit.SourceIP values.
const (
	AuditSourceFull      = "full"
	AuditSourceTruncated = "truncated"
	AuditSourceOff       = "off"
)

// AuditCheckpoint says how often core signs its audit log.
type AuditCheckpoint struct {
	// Every signs after so many events; default 1000.
	Every int `yaml:"every"`
	// Interval signs after so long when events were written; default 5m.
	Interval string `yaml:"interval"`
}

// Audit.OnFailure values.
const (
	AuditRefuse   = "refuse"
	AuditContinue = "continue"
)

// On reports whether the trail is on.
func (a Audit) On() bool { return a.Enabled == nil || *a.Enabled }

// SegmentBytes and MaxBytes are SegmentSize and MaxSize, which validate has
// checked; 0 when unset.
func (a Audit) SegmentBytes() int64 { n, _ := parseSize(a.SegmentSize); return n }
func (a Audit) MaxBytes() int64     { n, _ := parseSize(a.MaxSize); return n }

// IntervalDuration is Checkpoint.Interval, which validate has checked.
func (a AuditCheckpoint) IntervalDuration() time.Duration {
	d, _ := time.ParseDuration(a.Interval)
	return d
}

// Proxies answers TrustedProxies as prefixes; an address is a prefix of
// one. Entries Validate rejects are left out.
func (s Server) Proxies() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s.TrustedProxies {
		if pre, err := parseProxy(p); err == nil {
			out = append(out, pre)
		}
	}
	return out
}

func parseProxy(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if p.Addr().Is4In6() {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96), nil
	}
	return p.Masked(), nil
}

// RateLimit holds core's rate limits.
type RateLimit struct {
	// User limits each signed-in user, and each API token, on its own;
	// default 1200 a minute.
	User Limit `yaml:"user"`
	// Anonymous limits callers nobody signed in, guests included, by
	// address (see Server.TrustedProxies); default 300 a minute.
	Anonymous Limit `yaml:"anonymous"`
	// Webhook limits webhooks sent straight to kigumi, such as a git
	// host's, by address; default 3000 a minute.
	Webhook Limit `yaml:"webhook"`
}

// Limit is a token bucket: PerMinute requests a minute on average, up to
// Burst at once (default a quarter of PerMinute). PerMinute 0 is no limit.
type Limit struct {
	PerMinute *int `yaml:"perMinute"`
	Burst     int  `yaml:"burst"`
}

// Rate is the limit's requests a minute and burst, 0 when off.
func (l Limit) Rate() (perMinute, burst int) {
	if l.PerMinute == nil {
		return 0, 0
	}
	return *l.PerMinute, l.Burst
}

// Server.ContractCheck values.
const (
	ContractOff     = "off"
	ContractWarn    = "warn"
	ContractEnforce = "enforce"
)

// InternalURL returns the URL managed plugins use to reach core, derived from
// the configured listen address; see InternalURLFor. It never goes through the
// public ingress that BaseURL names.
func (s Server) InternalURL() string {
	host, port, err := net.SplitHostPort(s.Listen)
	if err != nil {
		return s.BaseURL
	}
	return internalURL(host, port)
}

// InternalURLFor returns the URL for the address a listener actually bound, or
// "" for an address that is not TCP. An unspecified address maps to the
// loopback address of its family; a specific address is used as it is.
func InternalURLFor(a net.Addr) string {
	t, ok := a.(*net.TCPAddr)
	if !ok || t == nil {
		return ""
	}
	host := ""
	if t.IP != nil {
		host = t.IP.String()
	}
	if t.Zone != "" {
		host += "%" + t.Zone
	}
	return internalURL(host, strconv.Itoa(t.Port))
}

// internalURL builds the URL of host:port, replacing a wildcard host by the
// loopback address of its family and escaping an IPv6 zone.
func internalURL(host, port string) string {
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return "http://" + strings.Replace(net.JoinHostPort(host, port), "%", "%25", 1)
}

// Log holds logging settings.
type Log struct {
	Level  string `yaml:"level"`  // LogDebug, LogInfo (default), LogWarn or LogError
	Format string `yaml:"format"` // LogJSON (default) or LogText, on stderr
	Schema string `yaml:"schema"` // SchemaOTel (default) or SchemaECS, on stderr
	// File is a log file core writes as well as stderr, with plugins'
	// lines, for an agent such as Filebeat to read.
	File LogFile `yaml:"file"`
	// Access says which requests core logs, and where.
	Access AccessLog `yaml:"access"`
	// OTLP sends the lines to an OpenTelemetry collector as well.
	OTLP *LogOTLP `yaml:"otlp"`
}

// LogFile is a log file: its path, format and rotation.
type LogFile struct {
	// Path is the file; relative paths resolve against the config
	// directory, which must exist. None by default.
	Path string `yaml:"path"`
	// Format is LogJSON (default) or LogText, whatever telemetry.log.format is.
	Format string `yaml:"format"`
	// Schema is SchemaOTel (default) or SchemaECS, whatever telemetry.log.schema is.
	Schema string `yaml:"schema"`
	// MaxSize, such as 100MB, rotates the file when it would grow past
	// it; none by default, for logrotate to rotate it.
	MaxSize string `yaml:"maxSize"`
	// MaxFiles is how many rotated files are kept; default 10.
	MaxFiles int `yaml:"maxFiles"`
}

// AccessLog says which requests core logs a line of, and where.
type AccessLog struct {
	// Mode is AccessAll (default), AccessErrors or AccessOff.
	Mode string `yaml:"mode"`
	// File, when set, holds the access lines alone, formatted and rotated
	// as telemetry.log.file says; relative paths resolve against the config
	// directory. Else they go with the rest of the log.
	File string `yaml:"file"`
}

// Access log modes.
const (
	AccessAll    = "all"
	AccessErrors = "errors" // answers of 400 and up
	AccessOff    = "off"
)

// MaxSizeBytes is MaxSize in bytes, which validate has checked; 0 when
// unset.
func (f LogFile) MaxSizeBytes() int64 {
	n, _ := parseSize(f.MaxSize)
	return n
}

// parseSize reads a size such as 100MB, 512K or 1GiB: K, M and G, with or
// without B or iB, are powers of 1024, as logrotate's are.
func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	num := strings.TrimRight(s, "KMGiBkmgb")
	unit := strings.ToUpper(strings.TrimSuffix(strings.TrimSuffix(s[len(num):], "B"), "i"))
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("not a size such as 100MB: %q", s)
	}
	switch unit {
	case "K":
		n <<= 10
	case "M":
		n <<= 20
	case "G":
		n <<= 30
	case "":
	default:
		return 0, fmt.Errorf("not a size such as 100MB: %q", s)
	}
	return n, nil
}

// Log levels and formats.
const (
	LogDebug = "debug"
	LogInfo  = "info"
	LogWarn  = "warn"
	LogError = "error"
	LogJSON  = "json"
	LogText  = "text"

	// SchemaOTel and SchemaECS name a line's fields: OpenTelemetry's
	// semantic conventions, or the Elastic Common Schema's.
	SchemaOTel = "otel"
	SchemaECS  = "ecs"
)

// LogLevel is the slog level of a valid level name.
func LogLevel(name string) slog.Level {
	switch name {
	case LogDebug:
		return slog.LevelDebug
	case LogWarn:
		return slog.LevelWarn
	case LogError:
		return slog.LevelError
	}
	return slog.LevelInfo
}

// ValidLogLevel reports whether name is a log level.
func ValidLogLevel(name string) bool {
	return name == LogDebug || name == LogInfo || name == LogWarn || name == LogError
}

// PluginLog is a managed plugin's own logging: its level, instead of
// telemetry.log.level.
type PluginLog struct {
	Level string `yaml:"level"`
}

// MaxPluginSeries is the most plugins[].telemetry.metrics.maxSeries may be, and
// DefaultPluginSeries what it is when unset.
const (
	DefaultPluginSeries = 2000
	MaxPluginSeries     = 100000
)

// PluginTelemetry is a plugin's own telemetry, plugins[].telemetry.
type PluginTelemetry struct {
	// Log changes a managed plugin's log level, nil for
	// telemetry.log.level.
	Log *PluginLog `yaml:"log"`
	// Metrics changes how core reads the plugin's metrics, nil for as the
	// manifest says.
	Metrics *PluginMetrics `yaml:"metrics"`
	// Tracing changes a managed plugin's own spans, nil for as
	// telemetry.tracing says.
	Tracing *PluginTracing `yaml:"tracing"`
}

// TelemetryLog is p's plugins[].telemetry.log, nil when unset.
func (p PluginRef) TelemetryLog() *PluginLog {
	if p.Telemetry == nil {
		return nil
	}
	return p.Telemetry.Log
}

// TelemetryMetrics is p's plugins[].telemetry.metrics, nil when unset.
func (p PluginRef) TelemetryMetrics() *PluginMetrics {
	if p.Telemetry == nil {
		return nil
	}
	return p.Telemetry.Metrics
}

// TelemetryTracing is p's plugins[].telemetry.tracing, nil when unset.
func (p PluginRef) TelemetryTracing() *PluginTracing {
	if p.Telemetry == nil {
		return nil
	}
	return p.Telemetry.Tracing
}

// PluginMetrics changes how core reads one plugin's metrics, for any plugin
// whose manifest has telemetry.metrics.
type PluginMetrics struct {
	// Enabled false stops core reading them; nil or true reads them.
	Enabled *bool `yaml:"enabled"`
	// MaxSeries is the most series core takes from it each scrape, 0 for
	// DefaultPluginSeries.
	MaxSeries int `yaml:"maxSeries"`
}

// On reports whether core reads the plugin's metrics.
func (m *PluginMetrics) On() bool { return m == nil || m.Enabled == nil || *m.Enabled }

// Limit is the most series core takes from the plugin each scrape.
func (m *PluginMetrics) Limit() int {
	if m == nil || m.MaxSeries == 0 {
		return DefaultPluginSeries
	}
	return m.MaxSeries
}

// PluginTracing changes a managed plugin's own spans, while
// telemetry.tracing is on.
type PluginTracing struct {
	// Enabled false gives the plugin none of the OTEL_* settings that send
	// its spans; nil or true gives them.
	Enabled *bool `yaml:"enabled"`
	// SampleRatio is the share of the traces the plugin starts itself that
	// it keeps, 0 to 1, nil for telemetry.tracing.sampleRatio. A trace core
	// started keeps core's choice.
	SampleRatio *float64 `yaml:"sampleRatio"`
}

// On reports whether the plugin sends its own spans.
func (t *PluginTracing) On() bool { return t == nil || t.Enabled == nil || *t.Enabled }

// Auth holds authentication settings.
type Auth struct {
	Users string `yaml:"users"` // "auth" (default): identity as the auth plugin returned it; "catalog": groups and profile from the catalog User entity
	// UnknownUsers is what users: catalog does with a user who has no User
	// entity: "deny" (default) treats them as not signed in, "claims" lets
	// them in as the auth plugin described them.
	UnknownUsers string   `yaml:"unknownUsers"`
	Sessions     Sessions `yaml:"sessions"`
	// Credentials bound delegated credentials, such as API tokens, which
	// act as a user who signed in earlier.
	Credentials Credentials `yaml:"credentials"`
}

// Credentials bound delegated credentials. Durations are Go durations.
type Credentials struct {
	OwnerMaxIdle string `yaml:"ownerMaxIdle"` // default 720h: a credential stops working when its owner was neither seen signed in nor confirmed by their auth plugin for this long; 0 is never
	OwnerRefresh string `yaml:"ownerRefresh"` // default 1h: ask the owner's auth plugin who they are now (auth.v1 user) when core's knowledge is older
}

// Durations are OwnerMaxIdle (0: never) and OwnerRefresh, which validate
// has checked.
func (c Credentials) Durations() (maxIdle, refresh time.Duration) {
	maxIdle, _ = time.ParseDuration(c.OwnerMaxIdle)
	refresh, _ = time.ParseDuration(c.OwnerRefresh)
	return maxIdle, refresh
}

// Sessions bounds the sign-in sessions core keeps for auth providers with
// auth.sessions: core. Durations are Go durations, such as 8h.
type Sessions struct {
	IdleTimeout string `yaml:"idleTimeout"` // default 8h: a session not used for this long ends
	MaxAge      string `yaml:"maxAge"`      // default 168h: a session ends this long after sign-in
	MaxPerUser  int    `yaml:"maxPerUser"`  // default 20: a user's oldest sessions end beyond this many
	// RecentSignIn is how long after a user proved who they are at their
	// sign-in it counts as recent, for actions that ask for a recent
	// sign-in, such as making an API token; default 15m.
	RecentSignIn string `yaml:"recentSignIn"`
}

// Recent is RecentSignIn, which validate has checked.
func (s Sessions) Recent() time.Duration {
	d, _ := time.ParseDuration(s.RecentSignIn)
	return d
}

// Durations are IdleTimeout and MaxAge, which validate has checked.
func (s Sessions) Durations() (idle, maxAge time.Duration) {
	idle, _ = time.ParseDuration(s.IdleTimeout)
	maxAge, _ = time.ParseDuration(s.MaxAge)
	return idle, maxAge
}

// Permissions holds authorization settings.
type Permissions struct {
	// PluginAccess asks the permission.v1 provider whether the user may
	// access each plugin. Unset, it is on whenever a plugin provides
	// permission.v1.
	PluginAccess *bool `yaml:"pluginAccess"`
	// Required refuses to run without a permission.v1 provider, so that
	// nothing is ever left unrestricted by mistake.
	Required bool `yaml:"required"`
	// Delegation is what a plugin takes for a person of a capability whose
	// contract owns permissions when neither its manifest nor kigumi.yml
	// says (delegation): DelegationAll, every permission, or
	// DelegationDeclared, none. Default DelegationAll.
	Delegation string `yaml:"delegation"`
}

// Values of permissions.delegation.
const (
	DelegationAll      = "all"
	DelegationDeclared = "declared"
)

// PluginAccessOn reports whether the plugin access check runs, given
// whether a plugin provides permission.v1.
func (p Permissions) PluginAccessOn(provided bool) bool {
	if p.PluginAccess != nil {
		return *p.PluginAccess
	}
	return provided
}

// ProviderProblem says what is wrong with p when provided says whether a
// plugin provides permission.v1, or "".
func (p Permissions) ProviderProblem(provided bool) string {
	switch {
	case provided:
		return ""
	case p.Required:
		return "permissions.required is true but no plugin provides permission.v1"
	case p.PluginAccess != nil && *p.PluginAccess:
		return "permissions.pluginAccess is true but no plugin provides permission.v1"
	}
	return ""
}

// PluginRef is one entry of the plugins list.
type PluginRef struct {
	Name string `yaml:"name"`
	// Title names this plugin, this one of it, for people, wherever core
	// names it: such as Dagu (prod) beside Dagu (staging). "" for the
	// manifest's.
	Title string `yaml:"title"`
	Run   string `yaml:"run"`
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
	// TokenFile holds an external plugin's token in place of Token, as a
	// mounted secret does; relative to the config file, read at boot.
	TokenFile string   `yaml:"tokenFile"`
	Mount     string   `yaml:"mount"`
	Requires  []string `yaml:"requires"`
	SharedFS  bool     `yaml:"sharedFs"`
	// Manifest is the path of a copy of the plugin's manifest, what it
	// prints with --manifest, for kigumi validate and kigumi schema when no
	// plugin.yml is next to a binary (external plugins). Core warns at boot
	// when the running plugin's manifest differs from it.
	Manifest string `yaml:"manifest"`
	// Isolation is how other plugins' pages embed this plugin's UI
	// extensions. "kit" (default) and "frame" run them sandboxed, able to
	// reach only the plugin's own API: kit has the page draw them with its UI
	// kit, frame shows them in a frame (and is what kit falls back to for an
	// extension that is not made of the kit). "native" puts them in
	// the page with the user's full session, for plugins the operator trusts.
	Isolation string `yaml:"isolation"`
	// Nav changes the plugin's entry in the navigation, nil for the
	// plugin's own.
	Nav *Nav `yaml:"nav"`
	// Identity changes how core names the users and groups of an auth
	// plugin, nil for as the plugin names them.
	Identity *PluginIdentity `yaml:"identity"`
	// Telemetry changes the plugin's metrics and spans, nil for as core's
	// say.
	Telemetry *PluginTelemetry `yaml:"telemetry"`
	// ServiceAccount binds a service account to the plugin, by name or
	// ref: the plugin may get that account's identity from core, and
	// none other's, to call capabilities as the account when no user is
	// asking, as a Kubernetes pod runs as its serviceAccountName. ""
	// for none.
	ServiceAccount string `yaml:"serviceAccount"`
	// AssumeServiceAccounts lets the plugin also get the identity of each
	// service account whose ServiceAccount entity names it in
	// spec.assumableBy, for work a team runs as an account of its own, such
	// as the workflows plugin starting a Workflow trigger's runs. It
	// takes both keys: this one, the operator's, and the entity's, its
	// owner team's.
	AssumeServiceAccounts bool `yaml:"assumeServiceAccounts"`
	// ExportEvents lets the plugin hear the events of every type that may
	// leave kigumi (an event type's export), to deliver them outside it,
	// such as notify-webhook to the webhooks teams subscribe them to. The
	// plugin still delivers each only to whoever holds the type's
	// permission on its entities.
	ExportEvents bool `yaml:"exportEvents"`
	// TrustRoot confirms that the plugin is part of the trust root: it
	// provides auth.v1, permission.v1 or catalog.v1, which policies rest
	// on, so its calls are plain system calls no policy scopes. Core
	// refuses to start when a plugin is in the trust root without it, or
	// has it without being in the trust root, so no plugin joins the
	// trust root without the operator saying so.
	TrustRoot bool `yaml:"trustRoot"`
	// Delegation narrows the manifest's delegation: by capability, the
	// contract permissions the plugin takes for a person when it calls the
	// capability for them. Core withholds the contract's others.
	Delegation map[string][]string `yaml:"delegation"`
	// Database puts the plugin's records elsewhere than the database
	// setting says, nil for as it says.
	Database *PluginDatabase `yaml:"database"`
	// Dev says how kigumi dev builds a managed plugin, nil for as it finds
	// out itself. Nothing else reads it.
	Dev *PluginDev `yaml:"dev"`
	// Env is a managed plugin's environment variables, set over what core
	// sets from telemetry.tracing and Telemetry.Tracing; KIGUMI_* are
	// core's and refused. Values are never logged.
	Env    map[string]string `yaml:"env"`
	Config map[string]any    `yaml:"config"`
	Line   int               `yaml:"-"` // line of the list item, for errors
}

// PluginIdentity is how core names an auth plugin's users and groups.
type PluginIdentity struct {
	// Prefix, when set, is put before every user and group name the plugin
	// hands over, as <prefix>.<name>, so its users can never be taken for
	// another plugin's. Set it on a plugin whose users are not the main
	// directory's, such as partners signing in with Google.
	Prefix string `yaml:"prefix"`
}

// EnvName is a plugins[].env variable name.
var EnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// IdentityPrefix matches an identity prefix: no dots, so the first dot of a
// prefixed name ends it.
var IdentityPrefix = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,14}[a-z0-9])?$`)

// IdentityPrefixes maps each plugin with an identity prefix to it.
func (c *Config) IdentityPrefixes() map[string]string {
	out := map[string]string{}
	for _, p := range c.Plugins {
		if p.Identity != nil && p.Identity.Prefix != "" {
			out[p.Name] = p.Identity.Prefix
		}
	}
	return out
}

// ServiceAccounts maps each plugin bound to a service account
// (plugins[].serviceAccount) to the account's full ref, such as
// serviceaccount:default/deploy-bot. Entries that do not parse are left
// out; Validate says what is wrong with them.
func (c *Config) ServiceAccounts() map[string]string {
	out := map[string]string{}
	for _, p := range c.Plugins {
		if ref, err := ServiceAccountRef(p.ServiceAccount); p.ServiceAccount != "" && err == nil {
			out[p.Name] = ref
		}
	}
	return out
}

// AssumeServiceAccounts is the set of plugins kigumi.yml lets assume the
// service accounts that name them (plugins[].assumeServiceAccounts).
func (c *Config) AssumeServiceAccounts() map[string]bool {
	out := map[string]bool{}
	for _, p := range c.Plugins {
		if p.AssumeServiceAccounts {
			out[p.Name] = true
		}
	}
	return out
}

// ExportEvents is the set of plugins kigumi.yml lets hear every event
// that may leave kigumi (plugins[].exportEvents).
func (c *Config) ExportEvents() map[string]bool {
	out := map[string]bool{}
	for _, p := range c.Plugins {
		if p.ExportEvents {
			out[p.Name] = true
		}
	}
	return out
}

// Delegation maps each plugin with plugins[].delegation to it.
func (c *Config) Delegation() map[string]map[string][]string {
	out := map[string]map[string][]string{}
	for _, p := range c.Plugins {
		if len(p.Delegation) > 0 {
			out[p.Name] = p.Delegation
		}
	}
	return out
}

// ServiceAccountRef is the full ref of a plugins[].serviceAccount, a name
// or a ref of a service account in the default namespace.
func ServiceAccountRef(s string) (string, error) {
	ref, err := entityref.Parse(s, "serviceaccount")
	switch {
	case err != nil:
		return "", err
	case ref.Kind != "serviceaccount" || ref.Namespace != "default":
		return "", fmt.Errorf("%q is not a service account in the default namespace", s)
	}
	return ref.String(), nil
}

// IdentityPrefixProblem says what is wrong with the identity prefixes
// given the auth plugins (auth.v1 providers): "" when nothing.
func (c *Config) IdentityPrefixProblem(authPlugins []string) string {
	for _, p := range c.Plugins {
		if p.Identity != nil && !slices.Contains(authPlugins, p.Name) {
			return "plugin " + p.Name + ": identity is only for auth plugins (auth.v1 providers)"
		}
	}
	return ""
}

// Picker is a named picker: the picker.v1 picker <plugin>/<id> that
// answers it and the parameters it is called with.
type Picker struct {
	Source string                  `yaml:"source"`
	Params map[string]PickerValues `yaml:"params"`
	Line   int                     `yaml:"-"` // line of the name, for errors
}

// PickerValues are a picker parameter's values, any of which may match:
// written as a list, or as one string of comma-separated values.
type PickerValues []string

// UnmarshalYAML takes a scalar, split at commas, or a list of scalars.
func (v *PickerValues) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*v = nil
		for _, part := range strings.Split(n.Value, ",") {
			*v = append(*v, strings.TrimSpace(part))
		}
		return nil
	case yaml.SequenceNode:
		*v = nil
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: a picker parameter value must be a string", c.Line)
			}
			*v = append(*v, strings.TrimSpace(c.Value))
		}
		return nil
	}
	return fmt.Errorf("line %d: a picker parameter must be a string or a list of strings", n.Line)
}

// ManifestFile is where kigumi validate and kigumi schema read p's manifest:
// its manifest, else the plugin.yml next to its binary, else "".
func (p PluginRef) ManifestFile() string {
	switch {
	case p.Manifest != "":
		return p.Manifest
	case p.Run != "":
		return filepath.Join(filepath.Dir(p.Run), "plugin.yml")
	}
	return ""
}

// PluginLogLevel is the level a managed plugin logs at.
func (c *Config) PluginLogLevel(p PluginRef) string {
	if l := p.TelemetryLog(); l != nil && l.Level != "" {
		return l.Level
	}
	return c.Telemetry.Log.Level
}

// Nav is the operator's change to a plugin's navigation entry: each field
// set replaces the plugin's own; Hidden leaves the entry out (its pages stay
// reachable).
type Nav struct {
	Label  string `yaml:"label"`
	Icon   string `yaml:"icon"`
	Order  *int   `yaml:"order"`
	Hidden bool   `yaml:"hidden"`
	// Badge is the badge.v1 badge the entry shows in place of the
	// plugin's own, plugin/id of a global badge, or NoBadge for none.
	Badge string `yaml:"badge"`
}

// NoBadge is a Nav's Badge that shows none.
const NoBadge = "none"

// The keys of each part of the config, which unknown keys are checked
// against, are the yaml keys of its type, so a field cannot be refused.
var (
	rootKeys    = keysOf[Config]()
	telemKeys   = keysOf[Telemetry]()
	traceKeys   = keysOf[Tracing]()
	browserKeys = keysOf[Browser]()
	logKeys     = keysOf[Log]()
	logFile     = keysOf[LogFile]()
	accessKeys  = keysOf[AccessLog]()
	serverKeys  = keysOf[Server]()
	eventKeys   = keysOf[Events]()
	metricKeys  = keysOf[Metrics]()
	rateKeys    = keysOf[RateLimit]()
	auditKeys   = keysOf[Audit]()
	limitKeys   = keysOf[Limit]()
	authKeys    = keysOf[Auth]()
	sessKeys    = keysOf[Sessions]()
	credKeys    = keysOf[Credentials]()
	permKeys    = keysOf[Permissions]()
	pluginKeys  = keysOf[PluginRef]()
	navKeys     = keysOf[Nav]()
	pluginLog   = keysOf[PluginLog]()
	identKeys   = keysOf[PluginIdentity]()
	// pluginObjects are the keys of each object under a plugins[] item, by
	// its dotted path there.
	pluginObjects = map[string][]string{
		"nav": navKeys, "identity": identKeys, "database": keysOf[PluginDatabase](), "dev": keysOf[PluginDev](),
		"telemetry": keysOf[PluginTelemetry](), "telemetry.log": pluginLog, "telemetry.metrics": keysOf[PluginMetrics](), "telemetry.tracing": keysOf[PluginTracing](),
	}
	pickerKeys = keysOf[Picker]()
	// configObjects are the objects of the config whose keys are checked,
	// by dotted path ("" the top level); plugins and pickers are lists and
	// maps, checked apart.
	configObjects = []struct {
		path string
		keys []string
	}{
		{"", rootKeys}, {"server", serverKeys}, {"server.rateLimit", rateKeys}, {"server.rateLimit.user", limitKeys},
		{"server.rateLimit.anonymous", limitKeys}, {"server.rateLimit.webhook", limitKeys}, {"server.events", eventKeys}, {"server.events.publishRate", limitKeys},
		{"telemetry", telemKeys}, {"telemetry.log", logKeys}, {"telemetry.log.file", logFile}, {"telemetry.log.access", accessKeys},
		{"telemetry.log.otlp", keysOf[LogOTLP]()}, {"telemetry.metrics", metricKeys}, {"telemetry.metrics.otlp", keysOf[MetricsOTLP]()}, {"telemetry.tracing", traceKeys},
		{"telemetry.browser", browserKeys}, {"telemetry.browser.rate", limitKeys},
		{"auth", authKeys}, {"auth.sessions", sessKeys}, {"auth.credentials", credKeys}, {"permissions", permKeys},
		{"database", keysOf[Database]()}, {"audit", auditKeys}, {"audit.checkpoint", keysOf[AuditCheckpoint]()}, {"audit.sinks[]", keysOf[AuditSink]()},
	}
	// movedKeys are keys that moved, and where to: an old config is told,
	// not read as before.
	movedKeys = map[string]string{
		"log": "telemetry.log", "server.metrics": "telemetry.metrics", "plugins[].log": "plugins[].telemetry.log",
	}
	envRef = regexp.MustCompile(`\$\{([^}]*)\}`)
)

// keysOf lists the yaml keys of T's fields, in their order.
func keysOf[T any]() []string {
	var out []string
	for f := range reflect.TypeFor[T]().Fields() {
		if k, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); k != "" && k != "-" {
			out = append(out, k)
		}
	}
	return out
}

// Plugin isolation values (PluginRef.Isolation).
const (
	IsolationKit    = "kit"
	IsolationFrame  = "frame"
	IsolationNative = "native"
)

// removedGuestMsg answers a config that still sets auth.guest, which core
// no longer has: guest access is an auth plugin like any other.
const removedGuestMsg = "auth.guest was removed: guest access is now an auth plugin; install the auth-guest plugin instead"

// NoAuthProvider is the error core and kigumi validate give when no plugin
// provides auth.v1.
const NoAuthProvider = "no auth plugin configured: add an auth plugin, e.g. auth-basic, auth-oidc or auth-guest"

// Version is the apiVersion of the config this kigumi reads.
const Version = "kigumi/v1"

// Load reads and parses the config file at path, with the KIGUMI__
// variables of the environment over it.
func Load(path string) (*Config, error) {
	return LoadEnv(path, os.Environ())
}

// LoadEnv is Load with environ, in os.Environ's form, for the environment.
// With path "" there is no file: the config is environ's KIGUMI__
// variables alone, and relative paths resolve against the working
// directory.
func LoadEnv(path string, environ []string) (*Config, error) {
	lookup := func(name string) (string, bool) {
		for _, kv := range slices.Backward(environ) {
			if k, v, ok := strings.Cut(kv, "="); ok && k == name {
				return v, true
			}
		}
		return "", false
	}
	if path == "" {
		if !HasEnv(environ) {
			return nil, errors.New("no config: give a config file, or set " + EnvPrefix + " variables")
		}
		dir, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve working directory: %w", err)
		}
		return parse(nil, dir, lookup, environ)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return parse(data, filepath.Dir(abs), lookup, environ)
}

// Parse decodes and validates config data. dir is the directory relative
// paths resolve against; lookupEnv resolves ${NAME} references.
func Parse(data []byte, dir string, lookupEnv func(string) (string, bool)) (*Config, error) {
	return parse(data, dir, lookupEnv, nil)
}

// parse is Parse with environ's KIGUMI__ variables set over data.
func parse(data []byte, dir string, lookupEnv func(string) (string, bool), environ []string) (*Config, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	cfg := &Config{Dir: dir, lines: map[string]int{}, Hash: sha256Hex(data), Sections: map[string]string{}, env: map[string]envSetting{}, refs: map[string][]string{}, noFile: data == nil}
	var errs Errors
	env := &envBinder{readFile: osReadFile, paths: cfg.env, mine: map[*yaml.Node]bool{}, sections: map[string][]string{}}
	noFile := cfg.noFile
	if len(doc.Content) == 0 && HasEnv(environ) {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		if noFile {
			// There is no file to say its format: the environment's is
			// this version's.
			doc.Content[0].Content = []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "apiVersion"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: Version}}
		}
	}
	if len(doc.Content) > 0 {
		root := doc.Content[0]
		if root.Kind == yaml.MappingNode {
			cfg.Sections = sectionHashes(root)
		}
		if root.Kind != yaml.MappingNode {
			return nil, errors.New("parse config: top level must be a mapping")
		}
		for _, o := range configObjects {
			v := root
			for step := range strings.SplitSeq(o.path, ".") {
				if step == "" {
					continue
				}
				if v = mapValue(v, step); v == nil || v.Kind != yaml.MappingNode {
					v = nil
					break
				}
			}
			if v == nil {
				continue
			}
			for _, fe := range checkKeys(v, o.path, o.keys) {
				if fe.Path == "auth.guest" {
					fe.Msg = removedGuestMsg
				} else if to, ok := movedKeys[fe.Path]; ok {
					fe.Msg = "moved to " + to
				}
				errs = append(errs, fe)
			}
		}
		if pl := mapValue(root, "plugins"); pl != nil && pl.Kind == yaml.SequenceNode {
			for i, item := range pl.Content {
				if item.Kind == yaml.MappingNode {
					for _, fe := range checkKeys(item, fmt.Sprintf("plugins[%d]", i), pluginKeys) {
						if to, ok := movedKeys["plugins[]."+strings.TrimPrefix(fe.Path, fmt.Sprintf("plugins[%d].", i))]; ok {
							fe.Msg = "moved to " + to
						}
						errs = append(errs, fe)
					}
					for _, name := range slices.Sorted(maps.Keys(pluginObjects)) {
						v := item
						for step := range strings.SplitSeq(name, ".") {
							if v = mapValue(v, step); v == nil || v.Kind != yaml.MappingNode {
								v = nil
								break
							}
						}
						if v != nil {
							errs = append(errs, checkKeys(v, fmt.Sprintf("plugins[%d].%s", i, name), pluginObjects[name])...)
						}
					}
				}
			}
		}
		if pk := mapValue(root, "pickers"); pk != nil && pk.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(pk.Content); i += 2 {
				if item := pk.Content[i+1]; item.Kind == yaml.MappingNode {
					errs = append(errs, checkKeys(item, "pickers."+pk.Content[i].Value, pickerKeys)...)
				}
			}
		}
		// The environment's KIGUMI__ variables go over the file, after its
		// keys are checked: they can only name known keys.
		errs = append(errs, env.apply(root, environ)...)
		errs = append(errs, expand(root, "", lookupEnv, cfg.lines, env.mine, cfg.refs)...)
		cfg.tree = root
		if err := root.Decode(cfg); err != nil {
			// Keep the key and ${VAR} errors found so far; the partly decoded
			// config is not validated.
			return nil, cfg.fromEnv(append(errs, decodeErrors(err)...))
		}
		if pl := mapValue(root, "plugins"); pl != nil && pl.Kind == yaml.SequenceNode {
			for i, item := range pl.Content {
				if i < len(cfg.Plugins) {
					cfg.Plugins[i].Line = item.Line
				}
			}
		}
		if pk := mapValue(root, "pickers"); pk != nil && pk.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(pk.Content); i += 2 {
				if p, ok := cfg.Pickers[pk.Content[i].Value]; ok {
					p.Line = pk.Content[i].Line
					cfg.Pickers[pk.Content[i].Value] = p
				}
			}
		}
	}
	cfg.SharedHash = cfg.Hash
	if len(cfg.env) > 0 {
		envHash(cfg.Sections, env.sections, func(path string) string {
			var i int
			fmt.Sscanf(path, "plugins[%d]", &i)
			if i < len(cfg.Plugins) {
				return cfg.Plugins[i].Name
			}
			return ""
		})
		var names, shared []string
		for path, s := range cfg.env {
			names = append(names, path+"\x00"+s.name)
			if !slices.Contains(replicaOwn, path) {
				shared = append(shared, path+"\x00"+s.name)
			}
		}
		file := cfg.Hash
		with := func(names []string) string {
			if len(names) == 0 {
				return file
			}
			slices.Sort(names)
			return sha256Hex([]byte(file + "\n" + strings.Join(names, "\n")))
		}
		cfg.Hash, cfg.SharedHash = with(names), with(shared)
	}
	cfg.applyDefaults()
	errs = append(errs, cfg.validate()...)
	if len(errs) > 0 {
		return nil, cfg.fromEnv(errs)
	}
	return cfg, nil
}

// replicaOwn are the settings a replica of core may have of its own, set by
// a KIGUMI__ variable.
var replicaOwn = []string{"audit.dir", "audit.instance", "server.dataDir", "server.listen", "telemetry.metrics.listen"}

// fromEnv names, in each of errs, the KIGUMI__ variable that set its
// field, or the object it is in, so the error points at the variable, not
// a line of the file the value is not in.
func (c *Config) fromEnv(errs Errors) Errors {
	for i, fe := range errs {
		if c.noFile {
			errs[i].Line = 0
		}
		if fe.Env != "" || fe.Path == "" {
			continue
		}
		best := ""
		for path := range c.env {
			if len(path) > len(best) && (fe.Path == path || strings.HasPrefix(fe.Path, path+".") || strings.HasPrefix(fe.Path, path+"[")) {
				best = path
			}
		}
		if best != "" {
			errs[i].Env, errs[i].Line = c.env[best].name, 0
		}
	}
	return errs
}

var typeErrLine = regexp.MustCompile(`^line (\d+): (.*)$`)

// decodeErrors turns a yaml decode error into field errors, one per type
// mismatch, taking the line from yaml's "line N: " prefix.
func decodeErrors(err error) Errors {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return Errors{{Line: 1, Msg: err.Error()}}
	}
	var errs Errors
	for _, msg := range te.Errors {
		fe := FieldError{Line: 1, Msg: msg}
		if m := typeErrLine.FindStringSubmatch(msg); m != nil {
			fe.Line, _ = strconv.Atoi(m[1])
			fe.Msg = m[2]
		}
		errs = append(errs, fe)
	}
	return errs
}

func (c *Config) applyDefaults() {
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if c.Server.ContractCheck == "" {
		c.Server.ContractCheck = ContractOff
	}
	if c.Auth.UnknownUsers == "" {
		c.Auth.UnknownUsers = "deny"
	}
	if c.Auth.Users == "" {
		c.Auth.Users = "auth"
	}
	for l, def := range map[*Limit]int{&c.Server.RateLimit.User: 1200, &c.Server.RateLimit.Anonymous: 300, &c.Server.RateLimit.Webhook: 3000} {
		if l.PerMinute == nil {
			l.PerMinute = &def
		}
		if l.Burst == 0 && *l.PerMinute > 0 {
			l.Burst = max(1, (*l.PerMinute+3)/4)
		}
	}
	if b := c.Telemetry.Browser; b != nil {
		if b.Rate.PerMinute == nil {
			def := 60
			b.Rate.PerMinute = &def
		}
		if b.Rate.Burst == 0 && *b.Rate.PerMinute > 0 {
			b.Rate.Burst = max(1, (*b.Rate.PerMinute+1)/2)
		}
	}
	ev := &c.Server.Events
	ev.Retention = cmp.Or(ev.Retention, "15m")
	if ev.MaxEvents == 0 {
		ev.MaxEvents = 50000
	}
	if ev.PublishRate.PerMinute == nil {
		def := 60000
		ev.PublishRate.PerMinute = &def
	}
	if ev.PublishRate.Burst == 0 && *ev.PublishRate.PerMinute > 0 {
		ev.PublishRate.Burst = 10000
	}
	ss := &c.Auth.Sessions
	ss.IdleTimeout = cmp.Or(ss.IdleTimeout, "8h")
	ss.RecentSignIn = cmp.Or(ss.RecentSignIn, "15m")
	ss.MaxAge = cmp.Or(ss.MaxAge, "168h")
	ss.MaxPerUser = cmp.Or(ss.MaxPerUser, 20)
	c.Permissions.Delegation = cmp.Or(c.Permissions.Delegation, DelegationAll)
	cr := &c.Auth.Credentials
	cr.OwnerMaxIdle = cmp.Or(cr.OwnerMaxIdle, "720h")
	cr.OwnerRefresh = cmp.Or(cr.OwnerRefresh, "1h")
	if c.Telemetry.Log.Level == "" {
		c.Telemetry.Log.Level = LogInfo
	}
	if c.Telemetry.Log.Format == "" {
		c.Telemetry.Log.Format = LogJSON
	}
	lf := &c.Telemetry.Log.File
	c.Telemetry.Log.Schema = cmp.Or(c.Telemetry.Log.Schema, SchemaOTel)
	lf.Format = cmp.Or(lf.Format, LogJSON)
	lf.Schema = cmp.Or(lf.Schema, SchemaOTel)
	if lf.MaxSize != "" {
		lf.MaxFiles = cmp.Or(lf.MaxFiles, 10)
	}
	c.Telemetry.Log.Access.Mode = cmp.Or(c.Telemetry.Log.Access.Mode, AccessAll)
	for _, p := range []*string{&lf.Path, &c.Telemetry.Log.Access.File} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(c.Dir, *p)
		}
	}
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	if c.Server.BaseURL == "" {
		if _, port, err := net.SplitHostPort(c.Server.Listen); err == nil {
			c.Server.BaseURL = "http://localhost:" + port
		}
	}
	if c.Server.DataDir == "" {
		c.Server.DataDir = "data"
	}
	if !filepath.IsAbs(c.Server.DataDir) {
		c.Server.DataDir = filepath.Join(c.Dir, c.Server.DataDir)
	}
	au := &c.Audit
	au.OnFailure = cmp.Or(au.OnFailure, AuditRefuse)
	au.SegmentSize = cmp.Or(au.SegmentSize, "64MB")
	au.Checkpoint.Every = cmp.Or(au.Checkpoint.Every, 1000)
	au.Checkpoint.Interval = cmp.Or(au.Checkpoint.Interval, "5m")
	au.SourceIP = cmp.Or(au.SourceIP, AuditSourceFull)
	if au.Dir == "" {
		au.Dir = filepath.Join(c.Server.DataDir, "audit")
	} else if !filepath.IsAbs(au.Dir) {
		au.Dir = filepath.Join(c.Dir, au.Dir)
	}
	if au.SigningKeyFile != "" && !filepath.IsAbs(au.SigningKeyFile) {
		au.SigningKeyFile = filepath.Join(c.Dir, au.SigningKeyFile)
	}
	if f := c.Telemetry.Metrics.TokenFile; f != "" && !filepath.IsAbs(f) {
		c.Telemetry.Metrics.TokenFile = filepath.Join(c.Dir, f)
	}
	if d := c.Database; d != nil {
		d.RolePrefix = cmp.Or(d.RolePrefix, "kigumi_")
		d.Migrate = cmp.Or(d.Migrate, DatabaseMigrateAuto)
		d.MaxConnections = cmp.Or(d.MaxConnections, 10)
		for _, f := range []*string{&d.KeyFile, &d.AdminURLFile} {
			if *f != "" && !filepath.IsAbs(*f) {
				*f = filepath.Join(c.Dir, *f)
			}
		}
	}
	for i := range c.Plugins {
		p := &c.Plugins[i]
		if d := p.Database; d != nil && d.URLFile != "" && !filepath.IsAbs(d.URLFile) {
			d.URLFile = filepath.Join(c.Dir, d.URLFile)
		}
		if d := p.Dev; d != nil && d.Dir != "" && !filepath.IsAbs(d.Dir) {
			d.Dir = filepath.Join(c.Dir, d.Dir)
		}
		if p.TokenFile != "" && !filepath.IsAbs(p.TokenFile) {
			p.TokenFile = filepath.Join(c.Dir, p.TokenFile)
		}
		if p.Run != "" && !filepath.IsAbs(p.Run) {
			p.Run = filepath.Join(c.Dir, p.Run)
		}
		if p.Manifest != "" && !filepath.IsAbs(p.Manifest) {
			p.Manifest = filepath.Join(c.Dir, p.Manifest)
		}
		if p.Isolation == "" {
			p.Isolation = IsolationKit
		}
	}
}

// line returns the line of the key at path, or fallback if unknown.
func (c *Config) line(path string, fallback int) int {
	if l, ok := c.lines[path]; ok {
		return l
	}
	return fallback
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func checkKeys(m *yaml.Node, path string, known []string) Errors {
	var errs Errors
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		ok := false
		for _, name := range known {
			ok = ok || name == k.Value
		}
		if !ok {
			errs = append(errs, FieldError{Path: join(path, k.Value), Line: k.Line, Msg: "unknown key"})
		}
	}
	return errs
}

// expand substitutes ${NAME} in every string scalar under n and records the
// line of every mapping key in lines, keyed by YAML path.
// Nodes in mine, set by KIGUMI__ variables, are taken as they are; refs
// records the variables each value used, by path.
func expand(n *yaml.Node, path string, lookupEnv func(string) (string, bool), lines map[string]int, mine map[*yaml.Node]bool, refs map[string][]string) Errors {
	var errs Errors
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			p := join(path, n.Content[i].Value)
			lines[p] = n.Content[i].Line
			errs = append(errs, expand(n.Content[i+1], p, lookupEnv, lines, mine, refs)...)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			errs = append(errs, expand(c, path+"["+strconv.Itoa(i)+"]", lookupEnv, lines, mine, refs)...)
		}
	case yaml.ScalarNode:
		if n.Tag != "!!str" || mine[n] {
			return nil
		}
		n.Value = envRef.ReplaceAllStringFunc(n.Value, func(ref string) string {
			name := envRef.FindStringSubmatch(ref)[1]
			refs[path] = append(refs[path], name)
			v, ok := lookupEnv(name)
			if !ok {
				errs = append(errs, FieldError{Path: path, Line: n.Line, Msg: fmt.Sprintf("environment variable %s is not set", name)})
			}
			return v
		})
	}
	return errs
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// sectionHashes hashes each top-level setting of root and each plugin, by
// name, as plugins.<name>.
func sectionHashes(root *yaml.Node) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, v := root.Content[i].Value, root.Content[i+1]
		if key == "plugins" && v.Kind == yaml.SequenceNode {
			for _, item := range v.Content {
				if n := mapValue(item, "name"); n != nil && n.Value != "" {
					b, _ := yaml.Marshal(item)
					out["plugins."+n.Value] = sha256Hex(b)
				}
			}
			continue
		}
		b, _ := yaml.Marshal(v)
		out[key] = sha256Hex(b)
	}
	return out
}
