package browser

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

const tracesJSON = `{"resourceSpans":[{"resource":{"attributes":[
  {"key":"service.name","value":{"stringValue":"made-up"}},
  {"key":"session.id","value":{"stringValue":"5f3a"}},
  {"key":"enduser.id","value":{"stringValue":"alice"}}]},
 "scopeSpans":[{"scope":{"name":"@opentelemetry/instrumentation-fetch"},"spans":[
  {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"b7ad6b7169203331","name":"HTTP GET","kind":3,
   "startTimeUnixNano":"1700000000000000000","endTimeUnixNano":"1700000000100000000",
   "attributes":[
    {"key":"url.full","value":{"stringValue":"https://kigumi.example/catalog/api/entities?q=secret#x"}},
    {"key":"http.target","value":{"stringValue":"/catalog/?token=abc"}},
    {"key":"http.request.header.authorization","value":{"stringValue":"Bearer x"}},
    {"key":"http.response.status_code","value":{"intValue":"200"}},
    {"key":"list","value":{"arrayValue":{"values":[{"stringValue":"a"}]}}}]},
  {"traceId":"00","spanId":"b7ad6b7169203331","name":"bad ids"}]}]}]}`

func logsJSON(records string) string {
	return `{"resourceLogs":[{"resource":{"attributes":[]},"scopeLogs":[{"scope":{"name":"kigumi"},"logRecords":[` + records + `]}]}]}`
}

func vital(name string, v string) string {
	return `{"eventName":"browser.web_vital","attributes":[{"key":"browser.web_vital.name","value":{"stringValue":"` + name + `"}},{"key":"browser.web_vital.value","value":{"doubleValue":` + v + `}}]}`
}

func TestTracesCleaned(t *testing.T) {
	s := New(Options{})
	req := &coltracepb.ExportTraceServiceRequest{}
	if err := decode(TypeJSON, []byte(tracesJSON), req); err != nil {
		t.Fatal(err)
	}
	if n := s.cleanTraces(req, Page{Plugin: "catalog"}); n != 1 {
		t.Fatalf("kept %d spans, want 1", n)
	}
	rs := req.ResourceSpans[0]
	res := map[string]string{}
	for _, kv := range rs.Resource.Attributes {
		res[kv.Key] = kv.Value.GetStringValue()
	}
	want := map[string]string{"service.name": ServiceName, "kigumi.plugin": "catalog", "session.id": "5f3a"}
	if len(res) != len(want) {
		t.Errorf("resource %v, want %v", res, want)
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("resource %s = %q, want %q", k, res[k], v)
		}
	}
	sp := rs.ScopeSpans[0].Spans[0]
	attrs := map[string]string{}
	for _, kv := range sp.Attributes {
		attrs[kv.Key] = kv.Value.GetStringValue()
	}
	if got := attrs["url.full"]; got != "https://kigumi.example/catalog/api/entities" {
		t.Errorf("url.full = %q", got)
	}
	if got := attrs["http.target"]; got != "/catalog/" {
		t.Errorf("http.target = %q", got)
	}
	for _, k := range []string{"http.request.header.authorization", "list"} {
		if _, ok := attrs[k]; ok {
			t.Errorf("%s kept", k)
		}
	}
	if _, ok := attrs["http.response.status_code"]; !ok {
		t.Error("status code dropped")
	}
	if got := testutil.ToFloat64(s.dropped.WithLabelValues(dropInvalid)); got != 1 {
		t.Errorf("dropped invalid = %v, want 1", got)
	}
}

func TestLogsCounted(t *testing.T) {
	s := New(Options{})
	body := logsJSON(strings.Join([]string{
		vital("LCP", "1234"),
		vital("CLS", "0.12"),
		vital("BOGUS", "1"),
		`{"eventName":"browser.page_load"}`,
		`{"attributes":[{"key":"event.name","value":{"stringValue":"browser.error"}},{"key":"browser.error.kind","value":{"stringValue":"rejection"}}],"body":{"stringValue":"failed at https://x.example/a?token=t"}}`,
		`{"eventName":"something.else"}`,
	}, ","))
	if err := s.Accept(Logs, "application/json; charset=utf-8", []byte(body), Page{Plugin: "docs"}); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(s.loads.WithLabelValues("docs")); got != 1 {
		t.Errorf("page loads = %v", got)
	}
	if got := testutil.ToFloat64(s.errs.WithLabelValues("docs", "rejection")); got != 1 {
		t.Errorf("rejections = %v", got)
	}
	if got := testutil.CollectAndCount(s.vitals); got != 1 {
		t.Errorf("vital series = %d, want 1 (LCP)", got)
	}
	if got := testutil.CollectAndCount(s.cls); got != 1 {
		t.Errorf("cls series = %d", got)
	}
	if got := testutil.ToFloat64(s.received.WithLabelValues(Logs)); got != 4 {
		t.Errorf("received = %v, want 4", got)
	}
	if got := testutil.ToFloat64(s.dropped.WithLabelValues(dropUnknownEvent)); got != 1 {
		t.Errorf("unknown events = %v", got)
	}
	if got := testutil.ToFloat64(s.dropped.WithLabelValues(dropInvalid)); got != 1 {
		t.Errorf("invalid = %v", got)
	}
}

func TestCutURLsInBody(t *testing.T) {
	v := cleanBody(str("x", "failed at https://x.example/a?token=t#f and http://y/b").Value)
	if got := v.GetStringValue(); got != "failed at https://x.example/a and http://y/b" {
		t.Errorf("got %q", got)
	}
}

func TestRefused(t *testing.T) {
	s := New(Options{})
	if err := s.Accept(Traces, "text/plain", []byte("x"), Page{}); !errors.Is(err, ErrType) {
		t.Errorf("text/plain: %v", err)
	}
	if err := s.Accept(Traces, TypeJSON, []byte("{not json"), Page{}); err == nil {
		t.Error("bad json taken")
	}
	if err := s.Accept(Traces, TypeJSON, []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"zz"}]}]}]}`), Page{}); err == nil {
		t.Error("bad hex taken")
	}
}

func TestForwarded(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]byte{}
	headers := http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path] = b
		headers = r.Header.Clone()
		mu.Unlock()
	}))
	defer srv.Close()
	s := New(Options{URL: srv.URL + "/", Headers: Headers("authorization=Basic%20abc, x-team = obs")})
	if err := s.Accept(Traces, TypeJSON, []byte(tracesJSON), Page{Plugin: "catalog"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(Logs, TypeJSON, []byte(logsJSON(`{"eventName":"browser.page_load"}`)), Page{Plugin: "catalog"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	tr := &coltracepb.ExportTraceServiceRequest{}
	if err := proto.Unmarshal(got["/v1/traces"], tr); err != nil || len(tr.ResourceSpans) != 1 {
		t.Fatalf("traces: %v %v", err, tr)
	}
	lg := &collogspb.ExportLogsServiceRequest{}
	if err := proto.Unmarshal(got["/v1/logs"], lg); err != nil || len(lg.ResourceLogs) != 1 {
		t.Fatalf("logs: %v %v", err, lg)
	}
	if headers.Get("Authorization") != "Basic abc" || headers.Get("X-Team") != "obs" || headers.Get("Content-Type") != TypeProtobuf {
		t.Errorf("headers %v", headers)
	}
}

func TestExportFailedCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	s := New(Options{URL: srv.URL})
	if err := s.Accept(Logs, TypeJSON, []byte(logsJSON(`{"eventName":"browser.page_load"}`)), Page{Plugin: "x"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.Shutdown(ctx)
	if got := testutil.ToFloat64(s.dropped.WithLabelValues(dropExportFailed)); got != 1 {
		t.Errorf("export_failed = %v", got)
	}
}

func TestMetricsRegister(t *testing.T) {
	r := prometheus.NewRegistry()
	for _, c := range New(Options{}).Collectors() {
		if err := r.Register(c); err != nil {
			t.Fatal(err)
		}
	}
}
