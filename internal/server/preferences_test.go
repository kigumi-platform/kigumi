package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/session"
)

// putPreferences PUTs body to /_kigumi/me/preferences as hdr, checked
// against the spec.
func putPreferences(e *sessionsEnv, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", myPreferencesPath, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	checkSpec("PUT", myPreferencesPath, rec)
	return rec
}

// A person sets and clears their own time zone and theme; /_kigumi/me shows
// them with kigumi.yml's zone, and plugins read the zone only. Only zone
// names and known themes are taken.
func TestMyPreferences(t *testing.T) {
	e := sessionsSetup(t)
	alice, _ := e.signIn(t, "alice", "a1")
	same := with(alice, "Sec-Fetch-Site", "same-origin")
	e.store.SeenUser("sso", session.Identity{Subject: "user:default/alice"}, time.Now())

	me := func() meResponse {
		var m meResponse
		if rec := e.call(t, "GET", "/_kigumi/me", alice); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &m) != nil {
			t.Fatalf("me: %d %s", rec.Code, rec.Body)
		}
		return m
	}
	if m := me(); m.Preferences == nil || m.Preferences.Timezone != "" {
		t.Fatalf("none chosen: %+v", m.Preferences)
	}
	if rec := putPreferences(e, `{"timezone":"Asia/Tokyo"}`, with(alice, "Sec-Fetch-Site", "cross-site")); rec.Code != 403 {
		t.Errorf("cross-site: %d", rec.Code)
	}
	if rec := putPreferences(e, `{"timezone":"Asia/Tokyo"}`, nil); rec.Code != 401 {
		t.Errorf("signed out: %d", rec.Code)
	}
	for _, bad := range []string{`{"timezone":"+09:00"}`, `{"timezone":"Mars/Olympus"}`, `{"zone":"UTC"}`, `nope`, `{"theme":"system"}`, `{"theme":"blue"}`} {
		if rec := putPreferences(e, bad, same); rec.Code != 400 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	rec := putPreferences(e, `{"timezone":"Asia/Tokyo","theme":"dark"}`, same)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"user":"user:default/alice"`) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if m := me(); m.Preferences.Timezone != "Asia/Tokyo" || m.Preferences.Theme != "dark" || m.Timezone != "" && m.Timezone != "UTC" {
		t.Errorf("me after set: %+v %q", m.Preferences, m.Timezone)
	}
	// A new sign-in, even by another provider, keeps what they chose.
	e.store.SeenUser("other", session.Identity{Subject: "user:default/alice", Name: "Alice"}, time.Now())
	if u, _, _ := e.store.User("user:default/alice"); u.Timezone != "Asia/Tokyo" || u.Theme != "dark" {
		t.Errorf("lost on sign-in: %+v", u)
	}
	// Plugins read it with their token; people cannot.
	if rec := e.call(t, "GET", userPreferencesPath+"?user=alice", alice); rec.Code != 401 {
		t.Errorf("as a person: %d", rec.Code)
	}
	rec = e.call(t, "GET", userPreferencesPath+"?user=alice&user=user:default/bob", bearer("shell"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"timezone":"Asia/Tokyo"`) || strings.Contains(rec.Body.String(), "bob") || strings.Contains(rec.Body.String(), "theme") {
		t.Errorf("plugin read: %d %s", rec.Code, rec.Body)
	}
	if rec := e.call(t, "GET", userPreferencesPath+"?user=group:default/dev", bearer("shell")); rec.Code != 400 {
		t.Errorf("group: %d", rec.Code)
	}
	if rec := putPreferences(e, `{}`, same); rec.Code != 200 || *me().Preferences != (preferences{}) {
		t.Errorf("clear: %d %s", rec.Code, rec.Body)
	}
}
