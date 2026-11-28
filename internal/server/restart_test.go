package server

import "testing"

// A managed plugin restarts for users with core.plugins.restart only, from
// this site; a plugin, a guest, another site or one core does not run is
// refused, and nothing is restarted for them.
func TestRestart(t *testing.T) {
	var asked []string
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Restart = func(name string) error {
			if name == "quiet" {
				return ErrNotManaged
			}
			asked = append(asked, name)
			return nil
		}
	})
	path := func(name string) string { return "/_kigumi/plugins/" + name + "/restart" }
	crossSite := as("admin")
	crossSite["Sec-Fetch-Site"] = "cross-site"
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
		{"sub", as("admin"), 202},
	} {
		if rec := do(e.h, "POST", path(c.name), c.hdr); rec.Code != c.code {
			t.Errorf("%s %v: %d %s", c.name, c.hdr, rec.Code, rec.Body)
		}
	}
	if len(asked) != 1 || asked[0] != "sub" {
		t.Errorf("restarted %v, want only sub", asked)
	}

	none := eventsSetup(t, EventsOptions{})
	if rec := do(none.h, "POST", path("sub"), as("admin")); rec.Code != 409 {
		t.Errorf("without Restart: %d %s", rec.Code, rec.Body)
	}
}
