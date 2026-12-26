package plugintest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fault is how a capability fails, as core answers a plugin that calls it.
type Fault string

const (
	Up      Fault = ""        // it works
	Missing Fault = "missing" // no plugin provides it: 404 capability_not_found
	Down    Fault = "down"    // its provider does not run: 503 provider_unavailable
	Crashed Fault = "crashed" // its provider breaks the connection: 502 provider_unreachable
	Slow    Fault = "slow"    // no answer until the caller gives up
	Broken  Fault = "broken"  // 200 with an answer that cannot be read
)

// faults are the ones Outages goes through.
var faults = []Fault{Missing, Down, Crashed, Slow, Broken}

// How long the plugin has to answer while a capability is slow, as core
// says in X-Kigumi-Timeout-Ms: little to refuse, and enough to give up on
// one capability and go on with the others otherwise. slack is for a busy
// machine; settle is how long it has to call the capability in the
// background, and to be back to normal once the capability is.
const (
	refuseWithin = time.Second
	goOnWithin   = 5 * time.Second
	slack        = time.Second
	settle       = 10 * time.Second
)

// Faults breaks capabilities of the fake core a plugin's tests run against.
// It is an http.Handler that goes between the two:
//
//	faults := plugintest.NewFaults(fakeCore)
//	core := httptest.NewServer(contracts.Core(faults))
type Faults struct {
	core http.Handler

	mu      sync.Mutex
	set     map[string]Fault
	calls   map[string]int           // of a capability since it was last set
	changed map[string]chan struct{} // closed when it is set again
}

// NewFaults returns core with every capability up.
func NewFaults(core http.Handler) *Faults {
	return &Faults{core: core, set: map[string]Fault{}, calls: map[string]int{}, changed: map[string]chan struct{}{}}
}

// Break starts a core that hands on to the fake core at url, already
// wrapped with Core, and answers its address. Point the plugin at it to
// break capabilities of a fake core that runs already.
func (s *Suite) Break(t *testing.T, url string) (*Faults, string) {
	t.Helper()
	to, err := neturl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	f := NewFaults(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(to) }})
	srv := httptest.NewServer(s.Core(f))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// Set makes capability fail as f says, or work again with Up. Calls that
// wait on a Slow one end.
func (f *Faults) Set(capability string, fault Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.changed[capability]; c != nil {
		close(c)
	}
	f.changed[capability] = make(chan struct{})
	f.set[capability] = fault
	f.calls[capability] = 0
}

// Calls is how often the plugin called capability since it was last set.
func (f *Faults) Calls(capability string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[capability]
}

func (f *Faults) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	list := false
	rest, ok := strings.CutPrefix(r.URL.Path, "/_kigumi/cap/")
	if !ok {
		rest, list = strings.CutPrefix(r.URL.Path, "/_kigumi/providers/")
	}
	if !ok && !list {
		f.core.ServeHTTP(w, r)
		return
	}
	capability, _, _ := strings.Cut(rest, "/")
	capability, _, _ = strings.Cut(capability, "@")
	f.mu.Lock()
	fault, changed := f.set[capability], f.changed[capability]
	f.calls[capability]++
	f.mu.Unlock()

	answer := func(status int, code, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
	}
	switch {
	case fault == Up:
		f.core.ServeHTTP(w, r)
	case list && fault == Missing:
		io.WriteString(w, `{"items": []}`)
	case list && fault == Down:
		f.listDown(w, r)
	case list: // core still takes it for ready
		f.core.ServeHTTP(w, r)
	case fault == Missing:
		answer(http.StatusNotFound, "capability_not_found", "no provider for capability "+capability)
	case fault == Down:
		answer(http.StatusServiceUnavailable, "provider_unavailable", "provider of capability "+capability+" is not available")
	case fault == Crashed:
		answer(http.StatusBadGateway, "provider_unreachable", "provider of capability "+capability+" is unreachable")
	case fault == Slow:
		io.Copy(io.Discard, r.Body) // else a caller that leaves is not noticed
		select {
		case <-r.Context().Done():
		case <-changed:
		}
		answer(http.StatusGatewayTimeout, "plugin_timeout", "provider of capability "+capability+" timed out")
	default:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"items": [{"kind": <html>`)
	}
}

// listDown answers core's list of providers with each of them unhealthy.
func (f *Faults) listDown(w http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	f.core.ServeHTTP(rec, r)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
		return
	}
	for _, p := range list.Items {
		p["status"] = "unhealthy"
	}
	json.NewEncoder(w).Encode(list)
}

// Outage is how to see what a plugin does while one capability fails.
type Outage struct {
	// Request is one that needs the capability. Outages sends it, with the
	// plugin's token, once for each fault, before and after it.
	Request func() *http.Request
	// Before, when set, runs before each request: it drops what the plugin
	// remembers for a while, or has it read again what it reads in the
	// background, so that the request meets the fault.
	Before func()
	// Missing is the status the plugin answers when nothing provides the
	// capability. 0: as when it is down for one it requires, and one below
	// 500 for one it can do without.
	Missing int
	// Pages says that only the plugin's pages, in the browser, call the
	// capability, never the plugin itself. Its answers are then the usual
	// ones whatever the capability does, and Request is one for such a page.
	Pages bool
	// Same compares two answers' bodies, for answers that change from one
	// request to the next; nil compares them whole.
	Same func(a, b []byte) bool
}

// Outages breaks each capability the plugin's manifest requires or uses, in
// every way one can fail, and checks that the plugin then does what the
// manifest's whenDown says:
//
//   - refuse: it answers 502, 503 or 504
//   - stale: it answers as before
//   - hide: it answers with the status it had before
//
// It must answer in the time it has, also when the capability does not, and
// as before once the capability is back. plugin is served as main serves it,
// with what holds its calls to the time limit. Main fails when a capability
// with a whenDown has no Outage.
func (s *Suite) Outages(t *testing.T, plugin http.Handler, core *Faults, outages map[string]Outage) {
	t.Helper()
	h := s.Handler(plugin)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/_kigumi/manifest", nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	h.ServeHTTP(rec, req)
	var m struct {
		Requires []string
		WhenDown map[string]string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest: %d %v", rec.Code, err)
	}
	names := make([]string, 0, len(outages))
	for c := range outages {
		names = append(names, c)
	}
	slices.Sort(names)
	for _, c := range names {
		if m.WhenDown[c] == "" {
			t.Errorf("%s: no whenDown in the manifest", c)
			continue
		}
		s.mu.Lock()
		s.broken[c] = true
		s.mu.Unlock()
		t.Run(c, func(t *testing.T) {
			s.outage(t, h, core, c, m.WhenDown[c], slices.Contains(m.Requires, c), outages[c])
		})
	}
}

func (s *Suite) outage(t *testing.T, h http.Handler, core *Faults, capability, whenDown string, required bool, o Outage) {
	same := o.Same
	if same == nil {
		same = bytes.Equal
	}
	ask := func(limit time.Duration) (*httptest.ResponseRecorder, time.Duration) {
		if o.Before != nil {
			o.Before()
		}
		r := o.Request()
		r.Header.Set("Authorization", "Bearer "+s.token)
		if limit > 0 {
			r.Header.Set("X-Kigumi-Timeout-Ms", strconv.FormatInt(limit.Milliseconds(), 10))
		}
		rec, start := httptest.NewRecorder(), time.Now()
		h.ServeHTTP(rec, r)
		return rec, time.Since(start)
	}
	core.Set(capability, Up)
	defer core.Set(capability, Up)
	usual, _ := ask(0)
	if usual.Code >= 400 {
		t.Fatalf("while everything works: %d %s", usual.Code, usual.Body)
	}
	for _, fault := range faults {
		t.Run(string(fault), func(t *testing.T) {
			core.Set(capability, fault)
			limit := goOnWithin
			if whenDown == "refuse" {
				limit = refuseWithin
			}
			got, took := ask(limit)
			// A read from before the fault can still be under way and serve
			// this request: then the next one meets the fault.
			called := func() bool { return core.Calls(capability) > 0 }
			for end := time.Now().Add(settle); !o.Pages && !within(time.Second, called) && time.Now().Before(end); {
				got, took = ask(limit)
			}
			if took > limit+slack {
				t.Errorf("answered after %s, with %s to answer", took.Round(time.Millisecond), limit)
			}
			if o.Pages {
				if n := core.Calls(capability); n > 0 || got.Code != usual.Code {
					t.Errorf("Pages: the plugin called %s %d times and answered %d, usually %d", capability, n, got.Code, usual.Code)
				}
				return
			}
			if !called() {
				t.Errorf("the plugin did not call %s: send a request that needs it, and have Before drop what the plugin remembers", capability)
			}
			if msg := verdict(fault, whenDown, required, o.Missing, usual, got, same); msg != "" {
				t.Errorf("%s\nusual: %d %s\nnow:   %d %s", msg, usual.Code, short(usual.Body.Bytes()), got.Code, short(got.Body.Bytes()))
			}
			core.Set(capability, Up)
			var back *httptest.ResponseRecorder
			if !within(settle, func() bool {
				back, _ = ask(0)
				return back.Code == usual.Code && same(usual.Body.Bytes(), back.Body.Bytes())
			}) {
				t.Fatalf("not as before %s after it was back\nusual: %d %s\nnow:   %d %s", settle, usual.Code, short(usual.Body.Bytes()), back.Code, short(back.Body.Bytes()))
			}
		})
	}
}

// verdict says what is wrong with the answer got while a capability fails;
// "" when it is as whenDown says.
func verdict(fault Fault, whenDown string, required bool, missing int, usual, got *httptest.ResponseRecorder, same func(a, b []byte) bool) string {
	if fault == Missing && missing != 0 {
		if got.Code != missing {
			return fmt.Sprintf("must answer %d when nothing provides it", missing)
		}
		return ""
	}
	if fault == Missing && !required {
		if got.Code >= 500 {
			return "must work without a capability it does not require"
		}
		return ""
	}
	switch whenDown {
	case "refuse":
		if got.Code != http.StatusBadGateway && got.Code != http.StatusServiceUnavailable && got.Code != http.StatusGatewayTimeout {
			return "whenDown is refuse: must answer 502, 503 or 504"
		}
	case "stale":
		if got.Code != usual.Code || !same(usual.Body.Bytes(), got.Body.Bytes()) {
			return "whenDown is stale: must answer as before"
		}
	case "hide":
		if got.Code != usual.Code {
			return fmt.Sprintf("whenDown is hide: must still answer %d", usual.Code)
		}
	}
	return ""
}

func within(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); ; time.Sleep(20 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

func short(b []byte) string {
	if len(b) > 600 {
		return string(b[:600]) + "…"
	}
	return string(b)
}
