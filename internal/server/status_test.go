package server

import (
	"encoding/json"
	"testing"
)

// The status is every plugin's detail with its breaker, for plugins and
// users with core.status.read only.
func TestStatus(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	for _, c := range []struct {
		hdr  map[string]string
		code int
	}{{as("admin"), 200}, {bearer("quiet"), 200}, {as("alice"), 403}, {nil, 401}} {
		if rec := do(e.h, "GET", statusPath, c.hdr); rec.Code != c.code {
			t.Errorf("%v: %d %s", c.hdr, rec.Code, rec.Body)
		}
	}
	rec := do(e.h, "GET", statusPath, as("admin"))
	var out struct {
		Items []struct {
			Name, Status string
			Conditions   []any
			Breaker      struct{ State string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 4 || out.Items[0].Status != "ready" || out.Items[0].Conditions == nil || out.Items[0].Breaker.State != "closed" {
		t.Errorf("%s", rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("cacheable")
	}
}
