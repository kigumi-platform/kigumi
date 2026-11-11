package server

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/session"
)

func TestUserActivity(t *testing.T) {
	env := multiSetup(t, false)
	store, err := session.Open(filepath.Join(t.TempDir(), "sessions.json"), session.Policy{IdleTimeout: time.Hour, MaxAge: time.Hour, MaxPerUser: 5})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.SeenUser("auth-basic", session.Identity{Subject: "user:default/alice"}, t0)
	get := func(maxIdle time.Duration, query string, hdr map[string]string) (int, string) {
		srv := New(Options{Registry: env.reg, Signer: env.signer, Sessions: store, OwnerMaxIdle: maxIdle})
		rec := do(srv, "GET", userActivityPath+query, hdr)
		return rec.Code, rec.Body.String()
	}
	if code, _ := get(time.Hour, "?user=alice", nil); code != 401 {
		t.Errorf("without a plugin token: %d", code)
	}
	code, body := get(48*time.Hour, "?user=alice&user=user:default/alice&user=bob", bearer("app"))
	var out struct{ Items []userActivity }
	if code != 200 || json.Unmarshal([]byte(body), &out) != nil || len(out.Items) != 1 {
		t.Fatalf("%d %s", code, body)
	}
	if a := out.Items[0]; a.User != "user:default/alice" || !a.LastActive.Equal(t0) || a.Until == nil || !a.Until.Equal(t0.Add(48*time.Hour)) {
		t.Errorf("%+v", a)
	}
	out.Items = nil
	if _, body := get(0, "?user=alice", bearer("app")); json.Unmarshal([]byte(body), &out) != nil || out.Items[0].Until != nil {
		t.Errorf("never idle: %s", body)
	}
	many := ""
	for range maxActivityUsers + 1 {
		many += "&user=alice"
	}
	for _, q := range []string{"", "?user=group:default/dev", "?x=1" + many} {
		if code, _ := get(time.Hour, q, bearer("app")); code != 400 {
			t.Errorf("%q: %d", q, code)
		}
	}
}
