package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/browser"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

const pageLoad = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":"browser.page_load"}]}]}]}`

func browserTelemetrySetup(t *testing.T, guest bool, auth Authenticator, b *BrowserTelemetry) http.Handler {
	t.Helper()
	return meSetup(t, guest, auth, true, &manifest.UI{Entry: "/login"}, func(o *Options) { o.Browser = b })
}

func sendBrowserTelemetry(h http.Handler, signal, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/_kigumi/telemetry/browser/v1/"+signal, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Referer", "http://example.com/app/things/1?q=x")
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	checkSpec("POST", req.URL.Path, rec)
	return rec
}

// Pages of signed-in users send; core counts by the plugin whose page it
// was, and refuses everyone else, each with its reason.
func TestBrowserTelemetry(t *testing.T) {
	alice := staticAuth{&identity.Identity{Subject: "user:default/alice", IdP: "idp"}}
	sink := browser.New(browser.Options{})
	b := &BrowserTelemetry{Sink: sink, SampleRatio: 0.5, Rate: Rate{PerMinute: 60, Burst: 3}}
	h := browserTelemetrySetup(t, false, alice, b)

	if rec := sendBrowserTelemetry(h, "logs", pageLoad, nil); rec.Code != 200 || rec.Body.String() != "{}" {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	if got := metricValue(t, h, "kigumi_browser_page_loads_total", map[string]string{"plugin": "app"}); got != 1 {
		t.Errorf("page loads for app = %v", got)
	}
	if rec := sendBrowserTelemetry(h, "logs", pageLoad, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(h, "logs", pageLoad, map[string]string{"Content-Type": "text/plain"}); rec.Code != 415 {
		t.Errorf("text/plain: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(h, "traces", "{", nil); rec.Code != 400 {
		t.Errorf("malformed: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(h, "logs", pageLoad, nil); rec.Code != 429 {
		t.Errorf("past the burst: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(h, "metrics", pageLoad, nil); rec.Code != 404 {
		t.Errorf("metrics: %d", rec.Code)
	}

	big := browserTelemetrySetup(t, false, alice, &BrowserTelemetry{Sink: sink})
	if rec := sendBrowserTelemetry(big, "logs", strings.Repeat(" ", browser.MaxBody+1), nil); rec.Code != 413 {
		t.Errorf("too large: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(browserTelemetrySetup(t, false, staticAuth{}, b), "logs", pageLoad, nil); rec.Code != 401 {
		t.Errorf("anonymous: %d", rec.Code)
	}
	if rec := sendBrowserTelemetry(browserTelemetrySetup(t, true, staticAuth{}, b), "logs", pageLoad, nil); rec.Code != 401 {
		t.Errorf("guest: %d", rec.Code)
	}
	guests := &BrowserTelemetry{Sink: sink, Guests: true}
	if rec := sendBrowserTelemetry(browserTelemetrySetup(t, true, staticAuth{}, guests), "logs", pageLoad, nil); rec.Code != 200 {
		t.Errorf("guest with guests: %d %s", rec.Code, rec.Body)
	}
	if rec := sendBrowserTelemetry(browserTelemetrySetup(t, false, alice, nil), "logs", pageLoad, nil); rec.Code != 404 {
		t.Errorf("off: %d", rec.Code)
	}
	for reason, want := range map[string]float64{
		browser.RejectCrossOrigin: 1, browser.RejectType: 1, browser.RejectMalformed: 1, browser.RejectRateLimited: 1,
		browser.RejectTooLarge: 1, browser.RejectUnauthenticated: 2,
	} {
		if got := metricValue(t, h, "kigumi_browser_rejected_total", map[string]string{"reason": reason}); got != want {
			t.Errorf("rejected %s = %v, want %v", reason, got, want)
		}
	}
}

// /_kigumi/me tells the shell what its pages send, only to users whose
// pages may.
func TestMeTelemetry(t *testing.T) {
	alice := staticAuth{&identity.Identity{Subject: "user:default/alice", IdP: "idp"}}
	b := &BrowserTelemetry{Sink: browser.New(browser.Options{}), SampleRatio: 0.25}
	for _, c := range []struct {
		name string
		h    http.Handler
		want bool
	}{
		{"user", browserTelemetrySetup(t, false, alice, b), true},
		{"off", browserTelemetrySetup(t, false, alice, nil), false},
		{"guest", browserTelemetrySetup(t, true, staticAuth{}, b), false},
		{"anonymous", browserTelemetrySetup(t, false, staticAuth{}, b), false},
	} {
		got := decodeMe(t, do(c.h, "GET", "/_kigumi/me", nil))
		if (got.Telemetry != nil) != c.want {
			t.Errorf("%s: telemetry %+v, want %v", c.name, got.Telemetry, c.want)
			continue
		}
		if c.want && (got.Telemetry.Browser.Endpoint != browserTelemetryPath || got.Telemetry.Browser.SampleRatio != 0.25) {
			t.Errorf("%s: %+v", c.name, got.Telemetry.Browser)
		}
	}
}

// A page's trace is continued while browser telemetry is on; another
// caller's is not.
func TestFromPage(t *testing.T) {
	s := &server{browser: &BrowserTelemetry{SampleRatio: 0.1}}
	page := httptest.NewRequest("GET", "/app/", nil)
	page.Header.Set("Sec-Fetch-Site", "same-origin")
	if !s.fromPage(page) {
		t.Error("same-origin page not continued")
	}
	for _, site := range []string{"", "cross-site", "same-site", "none"} {
		r := httptest.NewRequest("GET", "/app/", nil)
		r.Header.Set("Sec-Fetch-Site", site)
		if s.fromPage(r) {
			t.Errorf("Sec-Fetch-Site %q continued", site)
		}
	}
	if (&server{}).fromPage(page) {
		t.Error("continued with browser telemetry off")
	}
	if (&server{browser: &BrowserTelemetry{}}).fromPage(page) {
		t.Error("continued with sampleRatio 0")
	}
}

// metricValue is the value of the counter name with labels in h's
// metrics, 0 when there is none.
func metricValue(t *testing.T, h http.Handler, name string, labels map[string]string) float64 {
	t.Helper()
	mfs, err := Gatherer(h).Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	next:
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if v, ok := labels[lp.GetName()]; ok && v != lp.GetValue() {
					continue next
				}
			}
			return m.GetCounter().GetValue()
		}
	}
	return 0
}
