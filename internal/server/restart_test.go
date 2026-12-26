package server

import (
	"context"
	"encoding/json"
	"testing"
)

// A managed plugin restarts for users with core.plugins.restart only, from
// this site; a plugin, a guest, another site or one core does not run is
// refused, and nothing is restarted for them.
func TestRestart(t *testing.T) {
	var asked []string
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Restart = func(_ context.Context, name, by string) (EveryReplica, error) {
			if name == "quiet" {
				return EveryReplica{}, ErrNotManaged
			}
			asked = append(asked, name)
			return EveryReplica{}, nil
		}
	})
	path := func(name string) string { return "/_kigumi/plugins/" + name + "/restart" }
	crossSite := as("admin")
	crossSite["Sec-Fetch-Site"] = "cross-site"
	// An API token of admin's, as kigumi auth login makes: its scopes and
	// permissions narrow what admin may do, as in the browser.
	token := func(scopes, perms string) map[string]string {
		h := as("admin")
		h["X-Scopes"], h["X-Permissions"] = scopes, perms
		return h
	}
	for _, c := range []struct {
		name string
		hdr  map[string]string
		code int
	}{
		{"sub", nil, 401},
		{"sub", bearer("pub"), 401}, // a plugin may not restart another
		{"sub", as("alice"), 403},
		{"sub", crossSite, 403},
		{"nope", as("admin"), 404},
		{"quiet", as("admin"), 409},
		{"sub", token("*:read", ""), 403},                         // a read-only token, kigumi auth login's default
		{"sub", token("core:write", "core.status.read"), 403},     // a token not given the permission
		{"sub", token("core:write", "core.plugins.restart"), 202}, // a token given both
		{"sub", as("admin"), 202},
	} {
		if rec := do(e.h, "POST", path(c.name), c.hdr); rec.Code != c.code {
			t.Errorf("%s %v: %d %s", c.name, c.hdr, rec.Code, rec.Body)
		}
	}
	if len(asked) != 2 || asked[0] != "sub" || asked[1] != "sub" {
		t.Errorf("restarted %v, want only sub, twice", asked)
	}

	none := eventsSetup(t, EventsOptions{})
	if rec := do(none.h, "POST", path("sub"), as("admin")); rec.Code != 409 {
		t.Errorf("without Restart: %d %s", rec.Code, rec.Body)
	}
}

// The status says which plugins core runs, and offers restarting them only
// to a caller who may: a token without the permission is not offered it.
func TestStatusOffersRestart(t *testing.T) {
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Restart = func(context.Context, string, string) (EveryReplica, error) { return EveryReplica{}, nil }
		o.Managed = func(name string) bool { return name == "sub" }
		o.Version = "v1.2.3"
		o.HideVersion = true // from users, not from admins
	})
	offer := func(hdr map[string]string) (bool, map[string]bool) {
		t.Helper()
		rec := do(e.h, "GET", statusPath, hdr)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		checkSpec("GET", statusPath, rec)
		var out struct {
			Restart bool
			Version string
			Items   []struct {
				Name    string
				Managed bool
			}
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Version != "v1.2.3" {
			t.Errorf("version %q", out.Version)
		}
		managed := map[string]bool{}
		for _, it := range out.Items {
			managed[it.Name] = it.Managed
		}
		return out.Restart, managed
	}
	if restart, managed := offer(as("admin")); !restart || !managed["sub"] || managed["pub"] {
		t.Errorf("admin: restart %v, managed %v", restart, managed)
	}
	narrow := as("admin")
	narrow["X-Permissions"] = "core.status.read"
	if restart, _ := offer(narrow); restart {
		t.Error("offered to a token without core.plugins.restart")
	}
	if restart, _ := offer(bearer("pub")); restart {
		t.Error("offered to a plugin")
	}
}
