package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func TestClientOf(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/64")}
	for _, tc := range []struct {
		name, peer string
		xff        []string
		trusted    []netip.Prefix
		want       client
	}{
		{"direct", "203.0.113.5:4000", nil, trusted, client{ip: "203.0.113.5"}},
		{"no trusted proxies, no header", "203.0.113.5:4000", nil, nil, client{ip: "203.0.113.5"}},
		{"no trusted proxies, through a proxy", "10.1.1.1:4000", []string{"198.51.100.7"}, nil, client{ip: "10.1.1.1", unknownProxy: true}},
		{"through a trusted proxy", "10.1.1.1:4000", []string{"198.51.100.7"}, trusted, client{ip: "198.51.100.7"}},
		{"past every trusted proxy", "10.1.1.1:4000", []string{"198.51.100.7, 10.2.2.2", "10.3.3.3"}, trusted, client{ip: "198.51.100.7"}},
		// The caller's own header is left of what the proxy appended.
		{"forged by the caller", "10.1.1.1:4000", []string{"10.9.9.9, 1.2.3.4, 198.51.100.7"}, trusted, client{ip: "198.51.100.7"}},
		{"forged without a proxy", "203.0.113.5:4000", []string{"198.51.100.7"}, trusted, client{ip: "203.0.113.5"}},
		{"only trusted hops", "10.1.1.1:4000", []string{"10.2.2.2"}, trusted, client{ip: "10.2.2.2"}},
		{"malformed hop", "10.1.1.1:4000", []string{"bogus, 10.2.2.2"}, trusted, client{ip: "10.2.2.2"}},
		{"hop with a port", "10.1.1.1:4000", []string{"198.51.100.7:5555"}, trusted, client{ip: "198.51.100.7"}},
		{"IPv6", "[fd00::1]:4000", []string{"2001:db8::7"}, trusted, client{ip: "2001:db8::7"}},
		{"IPv4-mapped peer", "[::ffff:10.1.1.1]:4000", []string{"198.51.100.7"}, trusted, client{ip: "198.51.100.7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.peer
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := clientOf(r, tc.trusted); got != tc.want {
				t.Errorf("%+v, want %+v", got, tc.want)
			}
		})
	}
}

// The anonymous limit counts each caller behind a trusted proxy on its
// own, and leaves callers behind a proxy core does not trust unlimited
// rather than limiting them all as one.
func TestAnonymousLimitBehindProxy(t *testing.T) {
	env := multiSetup(t, false, authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, answer: guestID})
	limits := RateLimits{Anonymous: Rate{PerMinute: 60, Burst: 1}}
	get := func(h http.Handler, peer, xff string) int {
		r := httptest.NewRequest("GET", "/app/x", nil)
		r.RemoteAddr = peer
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}

	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg}, RateLimits: limits})
	for i := range 3 {
		if code := get(h, "10.1.1.1:4000", "198.51.100.7"); code != 200 {
			t.Fatalf("untrusted proxy, request %d: %d", i, code)
		}
	}

	h = New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg}, RateLimits: limits,
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	if code := get(h, "10.1.1.1:4000", "198.51.100.7"); code != 200 {
		t.Fatal(code)
	}
	if code := get(h, "10.1.1.1:4000", "198.51.100.7"); code != http.StatusTooManyRequests {
		t.Errorf("same caller again: %d", code)
	}
	if code := get(h, "10.1.1.1:4000", "198.51.100.8"); code != 200 {
		t.Errorf("another caller behind the proxy: %d", code)
	}
	// With proxies trusted, a caller reaching core directly cannot escape
	// the limit by sending the header.
	if code := get(h, "203.0.113.5:4000", "1.1.1.1"); code != 200 {
		t.Fatal(code)
	}
	if code := get(h, "203.0.113.5:4000", "2.2.2.2"); code != http.StatusTooManyRequests {
		t.Errorf("forged header: %d", code)
	}
}

// Plugins get the client core found as X-Forwarded-For, never what the
// caller sent.
func TestPluginsGetClient(t *testing.T) {
	env := multiSetup(t, false, authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, answer: guestID})
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg},
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	for _, c := range []struct{ peer, xff, want string }{
		{"10.1.1.1:4000", "198.51.100.7", "198.51.100.7"},
		{"10.1.1.1:4000", "1.1.1.1, 198.51.100.7, 10.2.2.2", "198.51.100.7"},
		{"203.0.113.5:4000", "1.1.1.1", "203.0.113.5"},
		{"203.0.113.5:4000", "", "203.0.113.5"},
	} {
		r := httptest.NewRequest("GET", "/app/x", nil)
		r.RemoteAddr = c.peer
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var got echoed
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if xff := got.Headers["X-Forwarded-For"]; len(xff) != 1 || xff[0] != c.want {
			t.Errorf("%s with %q: plugin got %q, want %s", c.peer, c.xff, xff, c.want)
		}
	}
}
