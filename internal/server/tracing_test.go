package server

import (
	"context"
	"net/http"
	"regexp"
	"testing"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

// keptSpans is an in-memory exporter that keeps its spans past Shutdown.
type keptSpans struct{ *tracetest.InMemoryExporter }

func (keptSpans) Shutdown(context.Context) error { return nil }

const (
	pluginTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	pluginSpan  = "00f067aa0ba902b7"
)

// TestTracing: a request makes a server span and, for its call to a
// plugin, a client span the plugin is told of; a plugin's capability call
// continues the plugin's trace, a browser's request does not.
func TestTracing(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
		{Name: "app", Requires: []string{"catalog.v1"}, Mount: "/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := keptSpans{tracetest.NewInMemoryExporter()}
	tr, err := tracing.New(context.Background(), config.Tracing{}, tracing.Options{Exporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range []string{"catalog", "app"} {
		c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		c.WrapTransport(tr.Wrap(n))
		e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
		if n == "app" {
			e.Requires = []string{"catalog.v1"}
		}
		reg.Add(e)
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), Tracing: tr})
	parent := "00-" + pluginTrace + "-" + pluginSpan + "-01"

	hdr := bearer("app")
	hdr["Traceparent"] = parent
	fromPlugin := decodeEcho(t, do(h, "GET", "/_kigumi/cap/catalog.v1/entities", hdr))
	fromBrowser := decodeEcho(t, do(h, "GET", "/catalog/x?code=secret", map[string]string{"Traceparent": parent, "X-Test-Route": "GET /{item}"}))
	// A latency bucket links to a trace that fell in it.
	om := do(h, "GET", "/_kigumi/metrics", map[string]string{"Accept": "application/openmetrics-text; version=1.0.0"})
	exemplar := regexp.MustCompile(`kigumi_request_duration_seconds_bucket\{plugin="catalog",route="GET /\{item\}",[^}]*\} 1 # \{trace_id="([0-9a-f]{32})"\}`)
	m := exemplar.FindStringSubmatch(om.Body.String())
	if err := tr.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 4 {
		t.Fatalf("%d spans: %v", len(spans), spans)
	}
	// Each request ends its client span, then its server span.
	capClient, capServer, pageClient, pageServer := spans[0], spans[1], spans[2], spans[3]
	attrs := func(s tracetest.SpanStub) map[string]string {
		m := map[string]string{}
		for _, kv := range s.Attributes {
			m[string(kv.Key)] = kv.Value.Emit()
		}
		return m
	}
	if capServer.SpanContext.TraceID().String() != pluginTrace || capServer.Parent.SpanID().String() != pluginSpan {
		t.Errorf("a plugin's trace is not continued: %s/%s", capServer.SpanContext.TraceID(), capServer.Parent.SpanID())
	}
	if a := attrs(capServer); capServer.Name != "GET /_kigumi/cap/" || a["kigumi.capability"] != "catalog.v1" || a["kigumi.caller"] != "app" || a["kigumi.plugin"] != "catalog" || a["kigumi.request_id"] == "" {
		t.Errorf("capability span %s %v", capServer.Name, a)
	}
	if m == nil || m[1] != pageServer.SpanContext.TraceID().String() {
		t.Errorf("no exemplar of the page's trace %s in:\n%s", pageServer.SpanContext.TraceID(), om.Body)
	}
	if pageServer.SpanContext.TraceID().String() == pluginTrace || len(pageServer.Links) != 1 {
		t.Errorf("a browser's trace is continued, or not linked: %s %v", pageServer.SpanContext.TraceID(), pageServer.Links)
	}
	if a := attrs(pageServer); pageServer.Name != "catalog GET /{item}" || a["kigumi.route"] != "GET /{item}" || a["http.route"] != "GET /" || a["url.path"] != "/catalog/x" || a["http.response.status_code"] != "200" {
		t.Errorf("page span %s %v", pageServer.Name, a)
	}
	for _, c := range []struct {
		client, server tracetest.SpanStub
		got            echoed
	}{{capClient, capServer, fromPlugin}, {pageClient, pageServer, fromBrowser}} {
		if c.client.Parent.SpanID() != c.server.SpanContext.SpanID() {
			t.Errorf("client span %s not under its server span", c.client.Name)
		}
		want := "00-" + c.server.SpanContext.TraceID().String() + "-" + c.client.SpanContext.SpanID().String() + "-01"
		if got := c.got.Headers[http.CanonicalHeaderKey("traceparent")]; len(got) != 1 || got[0] != want {
			t.Errorf("plugin told %v, want %s", got, want)
		}
	}
}
