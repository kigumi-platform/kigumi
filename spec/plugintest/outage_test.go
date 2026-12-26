package plugintest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// outagePlugin is a plugin that calls three capabilities, one for each
// whenDown, through core.
type outagePlugin struct {
	core string
	mu   sync.Mutex
	last string
}

func (p *outagePlugin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := func(capability string) (string, bool) {
		c := &http.Client{Timeout: 300 * time.Millisecond}
		resp, err := c.Get(p.core + "/_kigumi/cap/" + capability + "/x")
		if err != nil {
			return "", false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), resp.StatusCode == http.StatusOK && json.Valid(b)
	}
	switch r.URL.Path {
	case "/_kigumi/manifest":
		io.WriteString(w, `{"requires": ["a.v1"], "optional": ["b.v1", "c.v1"], "whenDown": {"a.v1": "refuse", "b.v1": "stale", "c.v1": "hide"}}`)
	case "/a":
		b, ok := call("a.v1")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, b)
	case "/b":
		b, ok := call("b.v1")
		p.mu.Lock()
		defer p.mu.Unlock()
		if ok {
			p.last = b
		}
		io.WriteString(w, p.last)
	case "/c":
		b, _ := call("c.v1")
		io.WriteString(w, "page "+b)
	}
}

func TestOutages(t *testing.T) {
	faults := NewFaults(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok": true}`) }))
	behind := httptest.NewServer(faults)
	defer behind.Close()
	s := New("tok")
	faults, url := s.Break(t, behind.URL) // the same, in front of one that runs
	p := &outagePlugin{core: url}
	get := func(path string) Outage {
		return Outage{Request: func() *http.Request { return httptest.NewRequest("GET", path, nil) }}
	}
	s.Outages(t, p, faults, map[string]Outage{"a.v1": get("/a"), "b.v1": get("/b"), "c.v1": get("/c")})

	if !openapitest.RunAll() {
		return
	}
	s.manifest = []byte(`{"requires": ["a.v1"], "optional": ["d.v1"], "whenDown": {"a.v1": "refuse", "d.v1": "hide"}}`)
	if bad := s.whenDownDeclared(); len(bad) != 1 || !strings.Contains(bad[0], "d.v1: no test breaks it") {
		t.Errorf("a capability no test breaks: %q", bad)
	}
}

func TestVerdict(t *testing.T) {
	ans := func(code int, body string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		r.WriteHeader(code)
		r.WriteString(body)
		return r
	}
	same := func(a, b []byte) bool { return string(a) == string(b) }
	usual := ans(200, "x")
	for _, tt := range []struct {
		fault    Fault
		whenDown string
		required bool
		missing  int
		got      *httptest.ResponseRecorder
		ok       bool
	}{
		{Down, "refuse", true, 0, ans(503, ""), true},
		{Down, "refuse", true, 0, ans(200, "x"), false},
		{Down, "refuse", true, 0, ans(404, ""), false},
		{Down, "refuse", true, 0, ans(500, ""), false},
		{Slow, "stale", true, 0, ans(200, "x"), true},
		{Slow, "stale", true, 0, ans(200, ""), false},
		{Broken, "hide", false, 0, ans(200, ""), true},
		{Broken, "hide", false, 0, ans(503, ""), false},
		{Missing, "refuse", true, 0, ans(200, ""), false},
		{Missing, "refuse", false, 0, ans(200, "y"), true},
		{Missing, "refuse", false, 0, ans(503, ""), false},
		{Missing, "refuse", false, 403, ans(200, ""), false},
	} {
		if msg := verdict(tt.fault, tt.whenDown, tt.required, tt.missing, usual, tt.got, same); (msg == "") != tt.ok {
			t.Errorf("%+v: %q", tt, msg)
		}
	}
}
