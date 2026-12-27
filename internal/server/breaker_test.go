package server

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// call admits one request and records how it went, answering the
// refusal's status, or 0 when it was let through.
func call(b *breakers, failed bool) int {
	rec := httptest.NewRecorder()
	a := b.admit(rec, nil, "p", false, 1)
	if a == nil {
		return rec.Code
	}
	a.record(failed, true)
	a.release()
	return 0
}

// The breaker opens after breakerTrips failures in a row, refuses at
// once with Retry-After while open, lets one probe through after the
// cool-down, opens again for twice as long when it fails, and closes on a
// success.
func TestBreaker(t *testing.T) {
	c := &clock{time.Unix(1000, 0)}
	b := newBreakers(c.now)
	for range breakerTrips - 1 {
		call(b, true)
	}
	call(b, false) // a success in between starts the count again
	for range breakerTrips - 1 {
		if code := call(b, true); code != 0 {
			t.Fatalf("refused before %d failures in a row", breakerTrips)
		}
	}
	if v := b.view("p"); v.State != breakerClosed || v.Failures != breakerTrips-1 {
		t.Fatalf("%+v", v)
	}
	call(b, true)
	rec := httptest.NewRecorder()
	if b.admit(rec, nil, "p", false, 1) != nil || rec.Code != 503 || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("open: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if v := b.view("p"); v.State != breakerOpen || v.Trips != 1 || !v.Until.Equal(c.t.Add(breakerMinCool)) {
		t.Fatalf("%+v", v)
	}
	if got := breakerStateOf(t, b, "p"); got != "open" {
		t.Errorf("kigumi_plugin_breaker_state says %q, want open", got)
	}
	c.t = c.t.Add(breakerMinCool)
	probe := b.admit(httptest.NewRecorder(), nil, "p", false, 1)
	if probe == nil {
		t.Fatal("no probe after the cool-down")
	}
	if code := call(b, false); code != 503 {
		t.Fatalf("a second request went through while probing: %d", code)
	}
	probe.record(true, true)
	probe.release()
	if v := b.view("p"); v.State != breakerOpen || !v.Until.Equal(c.t.Add(2*breakerMinCool)) || v.Trips != 2 {
		t.Fatalf("failed probe: %+v", v)
	}
	c.t = c.t.Add(2 * breakerMinCool)
	if code := call(b, false); code != 0 {
		t.Fatal("probe refused")
	}
	if v := b.view("p"); v.State != breakerClosed || v.Failures != 0 {
		t.Fatalf("closed: %+v", v)
	}
	// The cool-down starts small again.
	for range breakerTrips {
		call(b, true)
	}
	if v := b.view("p"); !v.Until.Equal(c.t.Add(breakerMinCool)) {
		t.Fatalf("cool-down after closing: %+v", v)
	}
}

// A canceled probe neither closes nor counts: the breaker stays open for
// the same cool-down.
func TestBreakerCanceledProbe(t *testing.T) {
	c := &clock{time.Unix(1000, 0)}
	b := newBreakers(c.now)
	for range breakerTrips {
		call(b, true)
	}
	c.t = c.t.Add(breakerMinCool)
	a := b.admit(httptest.NewRecorder(), nil, "p", false, 1)
	a.release()
	if v := b.view("p"); v.State != breakerOpen || !v.Until.Equal(c.t.Add(breakerMinCool)) {
		t.Fatalf("%+v", v)
	}
}

// The bulkhead caps requests in flight, and streams apart, so long
// streams do not take the room of short requests.
func TestBulkhead(t *testing.T) {
	b := newBreakers(nil)
	var held []*admission
	for range maxInFlight {
		held = append(held, b.admit(httptest.NewRecorder(), nil, "p", false, 1))
	}
	rec := httptest.NewRecorder()
	if b.admit(rec, nil, "p", false, 1) != nil || rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over the cap: %d", rec.Code)
	}
	if s := b.admit(httptest.NewRecorder(), nil, "p", true, 1); s == nil {
		t.Fatal("a stream was refused for want of room for requests")
	} else {
		s.release()
	}
	if b.admit(httptest.NewRecorder(), nil, "q", false, 1) == nil {
		t.Fatal("another plugin was refused")
	}
	held[0].release()
	held[0].release() // releases once
	if v := b.view("p"); v.InFlight != maxInFlight-1 || v.Streams != 0 {
		t.Fatalf("%+v", v)
	}
	if b.admit(httptest.NewRecorder(), nil, "p", false, 1) == nil {
		t.Fatal("refused after one ended")
	}
	for range maxStreamsEach {
		if b.admit(httptest.NewRecorder(), nil, "p", true, 1) == nil {
			t.Fatal("stream refused under its cap")
		}
	}
	if rec := httptest.NewRecorder(); b.admit(rec, nil, "p", true, 1) != nil || rec.Code != http.StatusServiceUnavailable {
		t.Fatal("streams past their cap")
	}
}

// Through the proxy: a plugin answering 502 opens its breaker, and core
// then answers 503 without calling it; its own 503 never counts.
func TestProxyBreaker(t *testing.T) {
	var calls int
	code := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	h := publicPluginHandler(t, srv.URL)
	for range 2 * breakerTrips {
		do(h, "GET", "/p/x", nil)
	}
	if calls != 2*breakerTrips {
		t.Fatalf("a plugin's own 503 opened its breaker: %d calls", calls)
	}
	code = http.StatusBadGateway
	for range breakerTrips {
		do(h, "GET", "/p/x", nil)
	}
	calls = 0
	rec := do(h, "GET", "/p/x", nil)
	if calls != 0 || rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("open breaker: %d calls, %d", calls, rec.Code)
	}
}

// publicPluginHandler is core with one plugin, p at /p, served from url,
// open to guests.
func publicPluginHandler(t *testing.T, url string) http.Handler {
	t.Helper()
	return publicPluginHandlerWith(t, url, nil)
}

// publicPluginHandlerWith is publicPluginHandler with core's event hub.
func publicPluginHandlerWith(t *testing.T, url string, events *EventHub) http.Handler {
	t.Helper()
	g, err := graph.Resolve([]graph.Node{{Name: "p", Mount: "/p"}})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	c, err := plugin.NewURLClient("p", url, "tok-p")
	if err != nil {
		t.Fatal(err)
	}
	reg.Add(&registry.Entry{Name: "p", Mount: "/p", Manifest: &manifest.Manifest{Version: "1.0.0"}, Client: c})
	reg.SetHealth("p", true, nil)
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), Events: events})
}

// TestProxiedStreamEndsWithHub: an event stream proxied to a plugin ends
// when core closes its hub, as it starts to shut down, so the HTTP server
// does not wait out its grace for a browser still listening; the plugin
// sees its request end.
func TestProxiedStreamEndsWithHub(t *testing.T) {
	gone := make(chan struct{})
	plug := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: hello\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(gone)
	}))
	t.Cleanup(plug.Close)
	hub := NewEventHub(EventsOptions{})
	front := httptest.NewServer(publicPluginHandlerWith(t, plug.URL, hub))
	t.Cleanup(front.Close)
	req, _ := http.NewRequest("GET", front.URL+"/p/stream", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: hello\n" {
		t.Fatalf("first line %q: %v", line, err)
	}
	hub.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the proxied stream outlived the hub")
	}
	if _, err := io.ReadAll(resp.Body); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("reading the rest: %v", err)
	}
}

// breakerStateOf is the state kigumi_plugin_breaker_state gives 1 for
// plugin.
func breakerStateOf(t *testing.T, b *breakers, plugin string) string {
	t.Helper()
	ch := make(chan prometheus.Metric, 64)
	stateCollector{b}.Collect(ch)
	close(ch)
	on := ""
	for m := range ch {
		var d dto.Metric
		if err := m.Write(&d); err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{}
		for _, l := range d.Label {
			labels[l.GetName()] = l.GetValue()
		}
		if labels["plugin"] == plugin && d.GetGauge().GetValue() == 1 {
			on += labels["state"]
		}
	}
	return on
}
