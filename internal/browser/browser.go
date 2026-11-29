// Package browser takes what the UI's pages send of themselves over OTLP/HTTP,
// telemetry.browser: it keeps what may leave the browser and nothing else,
// counts web vitals, page loads and script errors as metrics, and sends
// the spans and log records on to an OpenTelemetry collector. Sending never
// holds a page up: requests wait in a bounded queue, dropped and counted
// when it is full.
package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The signals pages send, as the last segment of their path.
const (
	Traces = "traces"
	Logs   = "logs"
)

// The events pages send as log records, by event.name.
const (
	EventWebVital = "browser.web_vital"
	EventPageLoad = "browser.page_load"
	EventError    = "browser.error"
)

// ServiceName is the service.name of every page's resource.
const ServiceName = "kigumi-browser"

// Media types pages send in, OTLP/HTTP's two.
const (
	TypeJSON     = "application/json"
	TypeProtobuf = "application/x-protobuf"
)

// MaxBody is the most a page may send at once.
const MaxBody = 64 << 10

// Limits on what one request carries; more is cut off, not refused.
const (
	maxItems      = 512
	maxAttrs      = 64
	maxEvents     = 32
	maxValue      = 1024
	maxText       = 4096 // a log body or stack trace
	maxName       = 128
	maxSessionID  = 64
	queueSize     = 64
	exportTimeout = 10 * time.Second
)

// Reasons a request is refused, as kigumi_browser_rejected_total says.
const (
	RejectUnauthenticated = "unauthenticated"
	RejectCrossOrigin     = "cross_origin"
	RejectTooLarge        = "too_large"
	RejectRateLimited     = "rate_limited"
	RejectMalformed       = "malformed"
	RejectType            = "unsupported_type"
)

// Reasons an item is dropped, as kigumi_browser_dropped_total says.
const (
	dropQueueFull    = "queue_full"
	dropExportFailed = "export_failed"
	dropUnknownEvent = "unknown_event"
	dropInvalid      = "invalid"
)

// ErrType is returned for a media type other than OTLP/HTTP's.
var ErrType = errors.New("want application/json or application/x-protobuf")

// Options say where what pages send goes.
type Options struct {
	// URL is the collector's OTLP/HTTP base URL; "" counts only.
	URL string
	// Headers go with each send, such as the collector's credentials.
	Headers map[string]string
	// Client sends; nil is a client of its own.
	Client *http.Client
	// Logger reports failed sends, at most once a minute.
	Logger *slog.Logger
}

// Sink takes pages' telemetry. Its zero value is not usable; see New.
type Sink struct {
	url     string
	headers map[string]string
	client  *http.Client
	log     *slog.Logger

	vitals   *prometheus.HistogramVec
	cls      *prometheus.HistogramVec
	loads    *prometheus.CounterVec
	errs     *prometheus.CounterVec
	received *prometheus.CounterVec
	rejected *prometheus.CounterVec
	dropped  *prometheus.CounterVec

	queue    chan export
	done     chan struct{}
	stop     sync.Once
	mu       sync.Mutex
	warnedAt time.Time
}

type export struct {
	path string
	body []byte
}

// Vitals are the web vitals pages send, with their buckets' unit: the
// timings in seconds, CLS unitless.
var Vitals = []string{"LCP", "INP", "FCP", "TTFB", "CLS"}

// New makes a Sink and starts its sender.
func New(opts Options) *Sink {
	s := &Sink{
		url:     strings.TrimRight(opts.URL, "/"),
		headers: opts.Headers,
		client:  opts.Client,
		log:     opts.Logger,
		vitals: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_browser_web_vital_seconds",
			Help:    "Web vitals pages measured, by the plugin whose page it was and vital: LCP, INP, FCP or TTFB. Buckets include Google's good and poor thresholds.",
			Buckets: []float64{0.05, 0.1, 0.2, 0.3, 0.5, 0.8, 1, 1.5, 1.8, 2.5, 3, 4, 5, 8, 12, 20},
		}, []string{"plugin", "vital"}),
		cls: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_browser_cls",
			Help:    "Cumulative layout shift pages measured, by plugin; good at most 0.1, poor over 0.25.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.15, 0.25, 0.4, 0.6, 1},
		}, []string{"plugin"}),
		loads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_browser_page_loads_total",
			Help: "Page loads pages reported, by plugin.",
		}, []string{"plugin"}),
		errs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_browser_errors_total",
			Help: "Script errors pages reported, by plugin and kind: error (uncaught) or rejection (an unhandled promise rejection).",
		}, []string{"plugin", "kind"}),
		received: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_browser_received_total",
			Help: "Spans and log records pages sent that core took, by signal: traces or logs.",
		}, []string{"signal"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_browser_rejected_total",
			Help: "Sends core refused, by reason: unauthenticated, cross_origin, too_large, rate_limited, malformed or unsupported_type.",
		}, []string{"reason"}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_browser_dropped_total",
			Help: "Spans, log records and sends core took but did not pass on, by reason: queue_full or export_failed (sends), unknown_event or invalid (items).",
		}, []string{"reason"}),
		queue: make(chan export, queueSize),
		done:  make(chan struct{}),
	}
	if s.client == nil {
		s.client = &http.Client{Timeout: exportTimeout}
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	for _, r := range []string{RejectUnauthenticated, RejectCrossOrigin, RejectTooLarge, RejectRateLimited, RejectMalformed, RejectType} {
		s.rejected.WithLabelValues(r)
	}
	for _, r := range []string{dropQueueFull, dropExportFailed, dropUnknownEvent, dropInvalid} {
		s.dropped.WithLabelValues(r)
	}
	for _, sig := range []string{Traces, Logs} {
		s.received.WithLabelValues(sig)
	}
	go s.send()
	return s
}

// Collectors are the Sink's metrics.
func (s *Sink) Collectors() []prometheus.Collector {
	return []prometheus.Collector{s.vitals, s.cls, s.loads, s.errs, s.received, s.rejected, s.dropped}
}

// Reject counts a refused send.
func (s *Sink) Reject(reason string) { s.rejected.WithLabelValues(reason).Inc() }

// Shutdown stops taking sends and waits, until ctx ends, for those queued
// to go.
func (s *Sink) Shutdown(ctx context.Context) error {
	s.stop.Do(func() { close(s.queue) })
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Page is where a send came from.
type Page struct {
	// Plugin is the plugin whose page it was, or "unknown".
	Plugin string
}

// Accept takes one send of signal, Traces or Logs, in the media type
// contentType. It returns ErrType for another media type and an error
// for a body that is not OTLP; anything else it takes, keeping what may
// leave the browser.
func (s *Sink) Accept(signal, contentType string, body []byte, page Page) error {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt != TypeJSON && mt != TypeProtobuf {
		return ErrType
	}
	var out proto.Message
	switch signal {
	case Traces:
		req := &coltracepb.ExportTraceServiceRequest{}
		if err := decode(mt, body, req); err != nil {
			return err
		}
		n := s.cleanTraces(req, page)
		s.received.WithLabelValues(Traces).Add(float64(n))
		if n == 0 {
			return nil
		}
		out = req
	case Logs:
		req := &collogspb.ExportLogsServiceRequest{}
		if err := decode(mt, body, req); err != nil {
			return err
		}
		n := s.cleanLogs(req, page)
		s.received.WithLabelValues(Logs).Add(float64(n))
		if n == 0 {
			return nil
		}
		out = req
	default:
		return fmt.Errorf("unknown signal %q", signal)
	}
	if s.url == "" {
		return nil
	}
	b, err := proto.Marshal(out)
	if err != nil {
		return err
	}
	select {
	case s.queue <- export{path: "/v1/" + signal, body: b}:
	default:
		s.dropped.WithLabelValues(dropQueueFull).Inc()
	}
	return nil
}

func (s *Sink) send() {
	defer close(s.done)
	for e := range s.queue {
		if err := s.post(e); err != nil {
			s.dropped.WithLabelValues(dropExportFailed).Inc()
			s.mu.Lock()
			warn := time.Since(s.warnedAt) > time.Minute
			if warn {
				s.warnedAt = time.Now()
			}
			s.mu.Unlock()
			if warn {
				s.log.Warn("could not send browser telemetry to the collector", "url", s.url+e.path, "error", err)
			}
		}
	}
}

func (s *Sink) post(e export) error {
	ctx, cancel := context.WithTimeout(context.Background(), exportTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+e.path, bytes.NewReader(e.body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", TypeProtobuf)
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("collector answered %s", resp.Status)
	}
	return nil
}

// decode reads an OTLP/HTTP body. OTLP's JSON writes trace and span ids
// in hex where protobuf's JSON wants base64, so those are turned first.
func decode(mt string, body []byte, m proto.Message) error {
	if mt == TypeProtobuf {
		return proto.Unmarshal(body, m)
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return err
	}
	if err := hexIDs(v); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m)
}

func hexIDs(v any) error {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			switch k {
			case "traceId", "spanId", "parentSpanId":
				if h, ok := x.(string); ok {
					b, err := hex.DecodeString(h)
					if err != nil {
						return fmt.Errorf("%s: %w", k, err)
					}
					v[k] = base64.StdEncoding.EncodeToString(b)
					continue
				}
			}
			if err := hexIDs(x); err != nil {
				return err
			}
		}
	case []any:
		for _, x := range v {
			if err := hexIDs(x); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanTraces keeps the spans that may leave the browser, under page's
// resource, and reports how many.
func (s *Sink) cleanTraces(req *coltracepb.ExportTraceServiceRequest, page Page) int {
	n := 0
	var keepRS []*tracepb.ResourceSpans
	for _, rs := range req.ResourceSpans {
		res := resourceOf(rs.Resource, page)
		var keepSS []*tracepb.ScopeSpans
		for _, ss := range rs.ScopeSpans {
			var keep []*tracepb.Span
			for _, sp := range ss.Spans {
				if n >= maxItems {
					break
				}
				if len(sp.TraceId) != 16 || len(sp.SpanId) != 8 || (len(sp.ParentSpanId) != 0 && len(sp.ParentSpanId) != 8) {
					s.dropped.WithLabelValues(dropInvalid).Inc()
					continue
				}
				sp.Name = truncate(sp.Name, maxName)
				sp.TraceState = ""
				sp.Attributes = cleanAttrs(sp.Attributes)
				sp.Links = nil
				if len(sp.Events) > maxEvents {
					sp.Events = sp.Events[:maxEvents]
				}
				for _, ev := range sp.Events {
					ev.Name = truncate(ev.Name, maxName)
					ev.Attributes = cleanAttrs(ev.Attributes)
				}
				if sp.Status != nil {
					sp.Status.Message = truncate(cutURLs(sp.Status.Message), maxValue)
				}
				keep = append(keep, sp)
				n++
			}
			if len(keep) > 0 {
				ss.Scope = cleanScope(ss.Scope)
				ss.Spans = keep
				keepSS = append(keepSS, ss)
			}
		}
		if len(keepSS) > 0 {
			rs.Resource = res
			rs.ScopeSpans = keepSS
			rs.SchemaUrl = ""
			keepRS = append(keepRS, rs)
		}
	}
	req.ResourceSpans = keepRS
	return n
}

// cleanLogs keeps the events pages may send, counting them, and reports
// how many.
func (s *Sink) cleanLogs(req *collogspb.ExportLogsServiceRequest, page Page) int {
	n := 0
	var keepRL []*logspb.ResourceLogs
	for _, rl := range req.ResourceLogs {
		res := resourceOf(rl.Resource, page)
		var keepSL []*logspb.ScopeLogs
		for _, sl := range rl.ScopeLogs {
			var keep []*logspb.LogRecord
			for _, lr := range sl.LogRecords {
				if n >= maxItems {
					break
				}
				if !s.count(lr, page) {
					continue
				}
				lr.Attributes = cleanAttrs(lr.Attributes)
				lr.Body = cleanBody(lr.Body)
				if len(lr.TraceId) != 16 || len(lr.SpanId) != 8 {
					lr.TraceId, lr.SpanId = nil, nil
				}
				keep = append(keep, lr)
				n++
			}
			if len(keep) > 0 {
				sl.Scope = cleanScope(sl.Scope)
				sl.LogRecords = keep
				keepSL = append(keepSL, sl)
			}
		}
		if len(keepSL) > 0 {
			rl.Resource = res
			rl.ScopeLogs = keepSL
			rl.SchemaUrl = ""
			keepRL = append(keepRL, rl)
		}
	}
	req.ResourceLogs = keepRL
	return n
}

// count turns one log record into metrics, and reports whether it is an
// event pages may send.
func (s *Sink) count(lr *logspb.LogRecord, page Page) bool {
	name := lr.EventName
	if name == "" {
		name = attrString(lr.Attributes, "event.name")
	}
	switch name {
	case EventPageLoad:
		s.loads.WithLabelValues(page.Plugin).Inc()
	case EventError:
		kind := attrString(lr.Attributes, "browser.error.kind")
		if kind != "rejection" {
			kind = "error"
		}
		s.errs.WithLabelValues(page.Plugin, kind).Inc()
	case EventWebVital:
		vital := attrString(lr.Attributes, "browser.web_vital.name")
		v, ok := attrNumber(lr.Attributes, "browser.web_vital.value")
		if !ok || v < 0 {
			s.dropped.WithLabelValues(dropInvalid).Inc()
			return false
		}
		var ex prometheus.Labels
		if len(lr.TraceId) == 16 {
			ex = prometheus.Labels{"trace_id": hex.EncodeToString(lr.TraceId)}
		}
		switch vital {
		case "CLS":
			if v > 100 {
				s.dropped.WithLabelValues(dropInvalid).Inc()
				return false
			}
			observe(s.cls.WithLabelValues(page.Plugin), v, ex)
		case "LCP", "INP", "FCP", "TTFB":
			if v > 3_600_000 { // milliseconds
				s.dropped.WithLabelValues(dropInvalid).Inc()
				return false
			}
			observe(s.vitals.WithLabelValues(page.Plugin, vital), v/1000, ex)
		default:
			s.dropped.WithLabelValues(dropInvalid).Inc()
			return false
		}
	default:
		s.dropped.WithLabelValues(dropUnknownEvent).Inc()
		return false
	}
	lr.EventName = name
	return true
}

func observe(o prometheus.Observer, v float64, ex prometheus.Labels) {
	if eo, ok := o.(prometheus.ExemplarObserver); ok && ex != nil {
		eo.ObserveWithExemplar(v, ex)
		return
	}
	o.Observe(v)
}

// resourceKeys are the resource attributes a page may say of itself; the
// rest, and anything naming the user, are left out.
var resourceKeys = map[string]bool{
	"session.id": true, "user_agent.original": true, "browser.platform": true, "browser.mobile": true,
	"browser.language": true, "telemetry.sdk.name": true, "telemetry.sdk.version": true, "telemetry.sdk.language": true,
	"service.version": true,
}

// resourceOf is the resource core gives a page's items: the page's own
// attributes core allows, its plugin and kigumi-browser as the service.
func resourceOf(in *resourcepb.Resource, page Page) *resourcepb.Resource {
	out := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
		str("service.name", ServiceName),
		str("kigumi.plugin", page.Plugin),
	}}
	if in == nil {
		return out
	}
	for _, kv := range in.Attributes {
		if !resourceKeys[kv.Key] || kv.Value == nil {
			continue
		}
		v, ok := scalar(kv.Value)
		if !ok {
			continue
		}
		if s, isStr := v.Value.(*commonpb.AnyValue_StringValue); isStr {
			limit := maxValue
			if kv.Key == "session.id" {
				limit = maxSessionID
			}
			if len(s.StringValue) > limit {
				continue
			}
		}
		out.Attributes = append(out.Attributes, &commonpb.KeyValue{Key: kv.Key, Value: v})
	}
	return out
}

func cleanScope(in *commonpb.InstrumentationScope) *commonpb.InstrumentationScope {
	if in == nil {
		return nil
	}
	return &commonpb.InstrumentationScope{Name: truncate(in.Name, maxName), Version: truncate(in.Version, maxName)}
}

// dropKey reports attribute keys that never leave the browser: who the user
// is, and request or response headers, which may hold credentials.
func dropKey(k string) bool {
	switch {
	case strings.HasPrefix(k, "enduser."), strings.HasPrefix(k, "user."),
		strings.HasPrefix(k, "http.request.header."), strings.HasPrefix(k, "http.response.header."),
		k == "url.query", k == "url.fragment", k == "client.address":
		return true
	}
	return false
}

// cleanAttrs keeps at most maxAttrs scalar attributes, URLs without their
// query and fragment, each value cut to maxValue.
func cleanAttrs(in []*commonpb.KeyValue) []*commonpb.KeyValue {
	var out []*commonpb.KeyValue
	for _, kv := range in {
		if len(out) >= maxAttrs {
			break
		}
		if kv == nil || kv.Value == nil || dropKey(kv.Key) || len(kv.Key) > maxName {
			continue
		}
		v, ok := scalar(kv.Value)
		if !ok {
			continue
		}
		if s, isStr := v.Value.(*commonpb.AnyValue_StringValue); isStr {
			limit := maxValue
			if kv.Key == "exception.stacktrace" {
				limit = maxText
			}
			s.StringValue = truncate(cutURLs(cutPath(kv.Key, s.StringValue)), limit)
		}
		out = append(out, &commonpb.KeyValue{Key: kv.Key, Value: v})
	}
	return out
}

// cleanBody keeps a string body, URLs cut, at most maxText long.
func cleanBody(v *commonpb.AnyValue) *commonpb.AnyValue {
	s, ok := v.GetValue().(*commonpb.AnyValue_StringValue)
	if !ok {
		return nil
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: truncate(cutURLs(s.StringValue), maxText)}}
}

// scalar is v when it is a string, bool, int or double; arrays, maps and
// bytes are left out.
func scalar(v *commonpb.AnyValue) (*commonpb.AnyValue, bool) {
	switch v.Value.(type) {
	case *commonpb.AnyValue_StringValue, *commonpb.AnyValue_BoolValue, *commonpb.AnyValue_IntValue, *commonpb.AnyValue_DoubleValue:
		return v, true
	}
	return nil, false
}

var urlInText = regexp.MustCompile(`(https?://[^\s?#"'<>]*)[?#][^\s"'<>]*`)

// cutURLs cuts the query and fragment off every URL in s: they hold codes,
// tokens and what people searched for.
func cutURLs(s string) string { return urlInText.ReplaceAllString(s, "$1") }

// cutPath cuts the query and fragment off a value that is a path, such as
// http.target.
func cutPath(key, v string) string {
	if !strings.HasPrefix(v, "/") || !(strings.Contains(key, "url") || strings.Contains(key, "target") || strings.Contains(key, "path")) {
		return v
	}
	if i := strings.IndexAny(v, "?#"); i >= 0 {
		return v[:i]
	}
	return v
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func attrString(as []*commonpb.KeyValue, key string) string {
	for _, kv := range as {
		if kv.Key == key {
			return kv.Value.GetStringValue()
		}
	}
	return ""
}

func attrNumber(as []*commonpb.KeyValue, key string) (float64, bool) {
	for _, kv := range as {
		if kv.Key != key || kv.Value == nil {
			continue
		}
		switch v := kv.Value.Value.(type) {
		case *commonpb.AnyValue_DoubleValue:
			return v.DoubleValue, true
		case *commonpb.AnyValue_IntValue:
			return float64(v.IntValue), true
		}
	}
	return 0, false
}

// Headers reads OTEL_EXPORTER_OTLP_HEADERS: key=value pairs, comma
// separated, URL-encoded.
func Headers(s string) map[string]string {
	out := map[string]string{}
	for _, p := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		k, _ = url.QueryUnescape(strings.TrimSpace(k))
		v, _ = url.QueryUnescape(strings.TrimSpace(v))
		if k != "" {
			out[k] = v
		}
	}
	return out
}
