package server

import (
	"net/http"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func TestLimiter(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	l := newLimiter(Rate{PerMinute: 60, Burst: 2}, func() time.Time { return now })
	for i := range 2 {
		if retry, _ := l.take("a"); retry != 0 {
			t.Fatalf("request %d limited", i)
		}
	}
	retry, started := l.take("a")
	if retry != time.Second || !started {
		t.Errorf("over: %v %v", retry, started)
	}
	if _, started := l.take("a"); started {
		t.Error("started twice")
	}
	if retry, _ := l.take("b"); retry != 0 {
		t.Error("b shares a's bucket")
	}
	now = now.Add(time.Second)
	if retry, _ := l.take("a"); retry != 0 {
		t.Error("not refilled")
	}
	// Refilled buckets are forgotten.
	now = now.Add(time.Hour)
	l.take("c")
	if len(l.buckets) != 1 {
		t.Errorf("remembers %d", len(l.buckets))
	}
	if newLimiter(Rate{}, time.Now) != nil {
		t.Error("zero rate limits")
	}
}

func TestRateLimits(t *testing.T) {
	bearer := map[string]string{"Authorization": "Bearer t"}
	t.Run("user", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "p", auth: &manifest.Auth{Label: "P"}, answer: userID("alice")})
		h := New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg}, RateLimits: RateLimits{User: Rate{PerMinute: 60, Burst: 2}}})
		for range 2 {
			if rec := do(h, "GET", "/api/app/x", bearer); rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		}
		for _, target := range []string{"/api/app/x", "/app/x", "/_kigumi/me"} {
			rec := do(h, "GET", target, bearer)
			if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" || rec.Header().Get("Retry-After") == "" {
				t.Errorf("%s: %d %v %s", target, rec.Code, rec.Header(), rec.Body)
			}
		}
		// Callers nobody signed in are not limited by default.
		anon := multiSetup(t, false, authProv{name: "p", auth: &manifest.Auth{Label: "P"}, answer: nullID})
		h = New(Options{Registry: anon.reg, Signer: anon.signer, Auth: PluginAuth{Registry: anon.reg}, RateLimits: RateLimits{User: Rate{PerMinute: 60, Burst: 1}}})
		for range 3 {
			if rec := do(h, "GET", "/_kigumi/me", nil); rec.Code != 200 {
				t.Fatalf("anonymous: %d", rec.Code)
			}
		}
	})
	t.Run("each credential on its own", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "tok", auth: &manifest.Auth{Label: "T"}, answer: `{"identity":{"sub":"alice","credential":"tok-1"}}`},
			authProv{name: "s", auth: &manifest.Auth{Label: "S", Cookies: []string{"s"}}, answer: userID("alice")})
		h := New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg}, RateLimits: RateLimits{User: Rate{PerMinute: 60, Burst: 1}}})
		if rec := do(h, "GET", "/api/app/x", bearer); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
		if rec := do(h, "GET", "/api/app/x", bearer); rec.Code != http.StatusTooManyRequests {
			t.Errorf("token again: %d", rec.Code)
		}
		if rec := do(h, "GET", "/api/app/x", map[string]string{"Cookie": "s=1"}); rec.Code != 200 {
			t.Errorf("the browser shares the token's limit: %d", rec.Code)
		}
	})
	t.Run("anonymous by address", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, answer: guestID})
		h := New(Options{Registry: env.reg, Signer: env.signer, Auth: PluginAuth{Registry: env.reg}, RateLimits: RateLimits{Anonymous: Rate{PerMinute: 60, Burst: 1}}})
		if rec := do(h, "GET", "/app/x", nil); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
		if rec := do(h, "GET", "/app/x", nil); rec.Code != http.StatusTooManyRequests {
			t.Errorf("guest again: %d", rec.Code)
		}
	})
}
