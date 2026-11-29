package tracing

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

const (
	callerTrace  = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerParent = "00f067aa0ba902b7"
	traceparent  = "00-" + callerTrace + "-" + callerParent + "-01"
)

func newTracing(t *testing.T, cfg config.Tracing) (*Tracing, *tracetest.InMemoryExporter) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tr, err := New(context.Background(), cfg, Options{Exporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Shutdown(context.Background()) })
	return tr, exp
}

func spans(t *testing.T, tr *Tracing, exp *tracetest.InMemoryExporter) tracetest.SpanStubs {
	t.Helper()
	if err := tr.sdk.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	return exp.GetSpans()
}

// serve runs h under a server span for a request carrying traceparent.
func serve(tr *Tracing, trusted bool, h http.HandlerFunc) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/_kigumi/me?code=secret", nil)
	r.Header.Set("Traceparent", traceparent)
	rec := httptest.NewRecorder()
	tr.Serve(rec, r, "GET /_kigumi/me", trusted, h)
	return rec
}

// TestServeTrust: a plugin's trace is continued; anyone else's starts a new
// trace linked to theirs, unless trustIncoming.
func TestServeTrust(t *testing.T) {
	for name, c := range map[string]struct {
		trusted, trustIncoming, joined bool
	}{
		"plugin":         {trusted: true, joined: true},
		"browser":        {},
		"trust incoming": {trustIncoming: true, joined: true},
	} {
		tr, exp := newTracing(t, config.Tracing{TrustIncoming: c.trustIncoming})
		serve(tr, c.trusted, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
		got := spans(t, tr, exp)
		if len(got) != 1 {
			t.Fatalf("%s: %d spans", name, len(got))
		}
		s := got[0]
		joined := s.SpanContext.TraceID().String() == callerTrace && s.Parent.SpanID().String() == callerParent
		if joined != c.joined {
			t.Errorf("%s: joined %v, trace %s parent %s", name, joined, s.SpanContext.TraceID(), s.Parent.SpanID())
		}
		if linked := len(s.Links) == 1 && s.Links[0].SpanContext.TraceID().String() == callerTrace; linked == c.joined {
			t.Errorf("%s: linked %v", name, linked)
		}
		attrs := map[string]string{}
		for _, kv := range s.Attributes {
			attrs[string(kv.Key)] = kv.Value.Emit()
		}
		if s.Name != "GET /_kigumi/me" || s.SpanKind != trace.SpanKindServer || attrs["url.path"] != "/_kigumi/me" || attrs["http.route"] != "GET /_kigumi/me" || attrs["http.response.status_code"] != "503" || s.Status.Code.String() != "Error" {
			t.Errorf("%s: %s %v %v %v", name, s.Name, s.SpanKind, attrs, s.Status)
		}
	}
}

// TestTransport: a call within a span gets a client span, carried to the
// plugin; the caller's trace context never is; a call outside any span is
// not traced.
func TestTransport(t *testing.T) {
	tr, exp := newTracing(t, config.Tracing{})
	var sent http.Header
	plugin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Clone()
		w.WriteHeader(502)
	}))
	defer plugin.Close()
	client := &http.Client{Transport: tr.Wrap("catalog")(http.DefaultTransport)}
	call := func(ctx context.Context) {
		r, _ := http.NewRequestWithContext(ctx, "GET", plugin.URL+"/x", nil)
		r.Header.Set("Traceparent", traceparent)
		r.Header.Set("Tracestate", "evil=1")
		r.Header.Set("Baggage", "user=mallory")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if r.Header.Get("Baggage") == "" {
			t.Error("the caller's request was changed")
		}
	}

	serve(tr, false, func(w http.ResponseWriter, r *http.Request) { call(r.Context()) })
	got := spans(t, tr, exp)
	if len(got) != 2 {
		t.Fatalf("%d spans", len(got))
	}
	client0, server := got[0], got[1]
	if client0.SpanKind != trace.SpanKindClient || client0.Name != "GET catalog" || client0.Parent.SpanID() != server.SpanContext.SpanID() || client0.Status.Code.String() != "Error" {
		t.Errorf("client span %s %v parent %s", client0.Name, client0.SpanKind, client0.Parent.SpanID())
	}
	want := "00-" + server.SpanContext.TraceID().String() + "-" + client0.SpanContext.SpanID().String() + "-01"
	if sent.Get("Traceparent") != want || sent.Get("Tracestate") != "" || sent.Get("Baggage") != "" {
		t.Errorf("sent %q %q %q, want %s", sent.Get("Traceparent"), sent.Get("Tracestate"), sent.Get("Baggage"), want)
	}

	exp.Reset()
	call(context.Background())
	if got := spans(t, tr, exp); len(got) != 0 || sent.Get("Traceparent") != "" || sent.Get("Baggage") != "" {
		t.Errorf("outside a span: %d spans, sent %q", len(got), sent.Get("Traceparent"))
	}
}

// TestOff: with tracing off nothing is recorded, a plugin's trace context
// passes through and nobody else's does.
func TestOff(t *testing.T) {
	tr, err := New(context.Background(), config.Tracing{}, Options{Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	var sent http.Header
	base := roundTripper(func(r *http.Request) (*http.Response, error) {
		sent = r.Header.Clone()
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	rt := tr.Wrap("catalog")(base)
	for _, trusted := range []bool{true, false} {
		serve(tr, trusted, func(w http.ResponseWriter, r *http.Request) {
			out, _ := http.NewRequestWithContext(r.Context(), "GET", "http://plugin/x", nil)
			out.Header.Set("Traceparent", "00-"+callerTrace+"-1111111111111111-01")
			rt.RoundTrip(out)
		})
		if got, want := sent.Get("Traceparent"), map[bool]string{true: traceparent, false: ""}[trusted]; got != want {
			t.Errorf("trusted %v: sent %q, want %q", trusted, got, want)
		}
	}
	var none *Tracing
	if none.Collectors() != nil || none.Shutdown(context.Background()) != nil || none.TrustIncoming() {
		t.Error("nil tracing does something")
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// failing fails every export.
type failing struct{ tracetest.InMemoryExporter }

func (f *failing) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return errors.New("collector down")
}

// TestCounted: spans sent and spans lost are counted.
func TestCounted(t *testing.T) {
	tr, exp := newTracing(t, config.Tracing{})
	serve(tr, false, func(http.ResponseWriter, *http.Request) {})
	spans(t, tr, exp)
	if n := testutil.ToFloat64(tr.exported); n != 1 {
		t.Errorf("exported %v", n)
	}
	bad, err := New(context.Background(), config.Tracing{}, Options{Exporter: &failing{}})
	if err != nil {
		t.Fatal(err)
	}
	serve(bad, false, func(http.ResponseWriter, *http.Request) {})
	serve(bad, false, func(http.ResponseWriter, *http.Request) {})
	bad.sdk.ForceFlush(context.Background())
	if n := testutil.ToFloat64(bad.failed); n != 2 {
		t.Errorf("failed %v", n)
	}
}

// TestSampleRatio: a ratio of 0 keeps no new trace, but a plugin's sampled
// trace is kept.
func TestSampleRatio(t *testing.T) {
	zero := 0.0
	tr, exp := newTracing(t, config.Tracing{SampleRatio: &zero})
	serve(tr, false, func(http.ResponseWriter, *http.Request) {})
	if got := spans(t, tr, exp); len(got) != 0 {
		t.Errorf("new trace kept at ratio 0: %d", len(got))
	}
	serve(tr, true, func(http.ResponseWriter, *http.Request) {})
	if got := spans(t, tr, exp); len(got) != 1 {
		t.Errorf("plugin's sampled trace dropped: %d", len(got))
	}
}

func TestEnabled(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	for name, c := range map[string]struct {
		cfg  config.Tracing
		env  map[string]string
		want bool
	}{
		"nothing":          {want: false},
		"endpoint":         {cfg: config.Tracing{Endpoint: "http://c:4318"}, want: true},
		"env":              {env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318"}, want: true},
		"traces env":       {env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://c:4318/v1/traces"}, want: true},
		"sdk disabled":     {cfg: config.Tracing{Endpoint: "http://c:4318"}, env: map[string]string{"OTEL_SDK_DISABLED": "TRUE"}, want: false},
		"sdk not disabled": {cfg: config.Tracing{Endpoint: "http://c:4318"}, env: map[string]string{"OTEL_SDK_DISABLED": "false"}, want: true},
	} {
		if got := Enabled(c.cfg, env(c.env)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestOTLP: spans go over OTLP/HTTP to the endpoint's /v1/traces, sent at
// the latest when core stops.
func TestOTLP(t *testing.T) {
	var paths []string
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Content-Type"))
	}))
	defer collector.Close()
	tr, err := New(context.Background(), config.Tracing{Endpoint: collector.URL + "/"}, Options{Getenv: func(string) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	serve(tr, false, func(http.ResponseWriter, *http.Request) {})
	if err := tr.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "POST /v1/traces application/x-protobuf" {
		t.Errorf("collector got %v", paths)
	}
	if n := testutil.ToFloat64(tr.exported); n != 1 {
		t.Errorf("exported %v", n)
	}
}

// TestPluginEnv: a managed plugin sends its spans where core does, as its
// own service in core's resource, sampled as core samples; never with
// core's credentials; nothing when tracing is off.
func TestPluginEnv(t *testing.T) {
	ratio := 0.25
	env := map[string]string{
		"OTEL_RESOURCE_ATTRIBUTES":       "deployment.environment=prod, service.name=kigumi-eu,service.version=9,kigumi.plugin=x",
		"OTEL_EXPORTER_OTLP_HEADERS":     "authorization=Bearer secret",
		"OTEL_EXPORTER_OTLP_CERTIFICATE": "/etc/ca.pem",
		"OTEL_EXPORTER_OTLP_CLIENT_KEY":  "/etc/client.key",
		"OTEL_BSP_SCHEDULE_DELAY":        "1000",
	}
	getenv := func(k string) string { return env[k] }
	got := PluginEnv(config.Tracing{Endpoint: "http://collector:4318/", SampleRatio: &ratio}, getenv, "catalog")
	want := map[string]string{
		"OTEL_SERVICE_NAME":              "catalog",
		"OTEL_EXPORTER_OTLP_ENDPOINT":    "http://collector:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL":    "http/protobuf",
		"OTEL_TRACES_EXPORTER":           "otlp",
		"OTEL_PROPAGATORS":               "tracecontext",
		"OTEL_TRACES_SAMPLER":            "parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG":        "0.25",
		"OTEL_EXPORTER_OTLP_CERTIFICATE": "/etc/ca.pem",
		"OTEL_BSP_SCHEDULE_DELAY":        "1000",
		"OTEL_RESOURCE_ATTRIBUTES":       "service.namespace=kigumi,kigumi.plugin=catalog,deployment.environment=prod",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	// The endpoint from core's environment, the traces one as it is.
	env = map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://c:4318/custom/traces"}
	got = PluginEnv(config.Tracing{}, getenv, "catalog")
	if got["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] != "https://c:4318/custom/traces" || got["OTEL_EXPORTER_OTLP_ENDPOINT"] != "" || got["OTEL_TRACES_SAMPLER_ARG"] != "1" {
		t.Errorf("from the environment: %v", got)
	}
	env = map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_SDK_DISABLED": "true"}
	if got := PluginEnv(config.Tracing{}, getenv, "catalog"); got != nil {
		t.Errorf("tracing off: %v", got)
	}
}
