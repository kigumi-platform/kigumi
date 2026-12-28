package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDev(t *testing.T) {
	st := DevState{Changed: time.Now().Add(-time.Minute), Plugins: []DevPlugin{{Name: "shop", State: DevBuildFailed, Since: time.Now().UTC(), Output: "main.go:3: no"}}}
	on := func(o *Options) {
		o.Dev = &Dev{State: func() DevState { return st }, BaseURL: "https://kigumi.example.com"}
	}
	h := meSetup(t, false, staticAuth{}, true, nil, on)
	ask := func(host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", devPath, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		checkSpec("GET", devPath, w)
		return w
	}
	// Any other name that leads here is another site's.
	for host, code := range map[string]int{"127.0.0.1:8080": 200, "localhost:8080": 200, "[::1]:8080": 200, "kigumi.example.com": 200, "evil.example": 403, "10.0.0.1:8080": 403} {
		if w := ask(host); w.Code != code {
			t.Errorf("host %s: %d, want %d", host, w.Code, code)
		}
	}
	var got struct {
		Age     int64
		Plugins []DevPlugin
	}
	if err := json.Unmarshal(ask("localhost").Body.Bytes(), &got); err != nil || got.Age < 60000 || got.Age > 90000 || len(got.Plugins) != 1 || got.Plugins[0] != st.Plugins[0] {
		t.Errorf("answer %+v, %v", got, err)
	}
	if !decodeMe(t, do(h, "GET", "/_kigumi/me", nil)).Dev {
		t.Error("/_kigumi/me does not tell pages to follow")
	}

	h = meSetup(t, false, staticAuth{}, true, nil)
	if w := ask("localhost"); w.Code != 404 {
		t.Errorf("with kigumi run: %d", w.Code)
	}
	if decodeMe(t, do(h, "GET", "/_kigumi/me", nil)).Dev {
		t.Error("/_kigumi/me says dev with kigumi run")
	}
}
