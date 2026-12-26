package server

import (
	"context"
	"strings"
	"testing"
)

// Users with core.config.reload reload kigumi.yml, from this site; nobody
// else, and no plugin: the file says what plugins may do.
func TestReload(t *testing.T) {
	calls := 0
	var fail error
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Reload = func(context.Context) (*Reload, error) {
			calls++
			return &Reload{Added: []string{"docs"}, Removed: []string{}, Restarted: []string{}, Updated: []string{}, NeedsRestart: []string{}, Warnings: []string{}}, fail
		}
	})
	const path = "/_kigumi/config/reload"
	cross := as("admin")
	cross["Sec-Fetch-Site"] = "cross-site"
	token := func(scopes, perms string) map[string]string {
		h := as("admin")
		h["X-Scopes"], h["X-Permissions"] = scopes, perms
		return h
	}
	for _, c := range []struct {
		hdr  map[string]string
		code int
	}{
		{nil, 401}, {bearer("pub"), 401}, {as("alice"), 403}, {cross, 403}, {token("*:read", ""), 403},
		{token("core:write", "core.plugins.restart"), 403},
	} {
		if rec := do(e.h, "POST", path, c.hdr); rec.Code != c.code {
			t.Errorf("%v: %d %s", c.hdr, rec.Code, rec.Body)
		}
	}
	if calls != 0 {
		t.Fatalf("reloaded %d times for callers who may not", calls)
	}
	if rec := do(e.h, "POST", path, as("admin")); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"added":["docs"]`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	fail = &RejectedConfig{Problems: []string{"line 3: unknown key"}}
	if rec := do(e.h, "POST", path, as("admin")); rec.Code != 422 || !strings.Contains(rec.Body.String(), "line 3") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	none := eventsSetup(t, EventsOptions{})
	if rec := do(none.h, "POST", path, as("admin")); rec.Code != 409 {
		t.Errorf("without Reload: %d", rec.Code)
	}
}
