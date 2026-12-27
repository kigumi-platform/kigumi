package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

func doBody(e *eventsEnv, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	checkSpec(method, req.URL.Path, rec)
	return rec
}

// Legal holds are placed and released by users with core.audit.hold.manage,
// from this site, each recorded with its reason; those with
// core.audit.hold.read see them; the log's sinks get them with each batch.
func TestHoldsAPI(t *testing.T) {
	var holds *audit.Holds
	e, l := auditSetup(t, audit.Options{}, func(a *Audit) {
		h, err := audit.OpenHolds(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		holds, a.Holds = h, h
	})
	crossSite := as("admin")
	crossSite["Sec-Fetch-Site"] = "cross-site"
	body := `{"reason":"Matter 114","actor":"user:default/bob","from":"2026-06-01","reviewBy":"2027-06-30"}`
	for _, c := range []struct {
		hdr  map[string]string
		body string
		code int
	}{
		{nil, body, 401},
		{as("alice"), body, 403},
		{as("auditor"), body, 403}, // reads, does not place
		{crossSite, body, 403},
		{as("admin"), `{"reason":""}`, 400},
		{as("admin"), `{"reason":"x","type":"Core.*"}`, 400},
		{as("admin"), `{"reason":"x","from":"soon"}`, 400},
		{as("admin"), `{"reason":"x","nope":1}`, 400},
	} {
		if rec := doBody(e, "POST", holdsPath, c.body, c.hdr); rec.Code != c.code {
			t.Errorf("%v %s: %d %s", c.hdr, c.body, rec.Code, rec.Body)
		}
	}
	rec := doBody(e, "POST", holdsPath, body, as("admin"))
	if rec.Code != 201 {
		t.Fatalf("place: %d %s", rec.Code, rec.Body)
	}
	var h specaudit.Hold
	json.Unmarshal(rec.Body.Bytes(), &h)
	if h.CreatedBy != "user:default/admin" || h.Actor != "user:default/bob" || h.From == nil || h.Source != specaudit.HoldAPI {
		t.Errorf("hold %+v", h)
	}

	for _, c := range []struct {
		who    string
		code   int
		manage bool
	}{{"alice", 403, false}, {"auditor", 200, false}, {"admin", 200, true}} {
		rec := do(e.h, "GET", holdsPath, as(c.who))
		var page struct {
			Items  []specaudit.Hold
			Manage bool
		}
		json.Unmarshal(rec.Body.Bytes(), &page)
		if rec.Code != c.code || c.code == 200 && (len(page.Items) != 1 || page.Manage != c.manage) {
			t.Errorf("%s lists: %d %s", c.who, rec.Code, rec.Body)
		}
	}

	release := holdsPath + "/" + h.ID + "/release"
	if rec := doBody(e, "POST", release, `{"reason":"Settled"}`, as("auditor")); rec.Code != 403 {
		t.Errorf("auditor releases: %d", rec.Code)
	}
	if rec := doBody(e, "POST", holdsPath+"/hold-nope/release", `{"reason":"Settled"}`, as("admin")); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
	if rec := doBody(e, "POST", release, `{"reason":"Settled"}`, as("admin")); rec.Code != 200 {
		t.Fatalf("release: %d %s", rec.Code, rec.Body)
	}
	if active, _, _ := holds.Active(); len(active) != 0 {
		t.Error("still active")
	}

	var got []string
	for _, ev := range auditEvents(t, l, "core.audit.hold.create", "core.audit.hold.release") {
		if ev.Outcome == "success" {
			got = append(got, ev.Type+" "+ev.Data["id"].(string)+" "+ev.Data["reason"].(string)+" "+ev.Actor.Sub)
		}
	}
	want := []string{
		"core.audit.hold.create " + h.ID + " Matter 114 user:default/admin",
		"core.audit.hold.release " + h.ID + " Settled user:default/admin",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("recorded %v", got)
	}
	creates := auditEvents(t, l, "core.audit.hold.create")
	for _, ev := range creates {
		if ev.Outcome == "success" && (ev.Data["actor"] != "user:default/bob" || ev.Resource == nil || ev.Resource.ID != h.ID) {
			t.Errorf("create event %+v", ev)
		}
	}

	// Without an audit trail there are no holds.
	none := eventsSetup(t, EventsOptions{})
	if rec := do(none.h, "GET", holdsPath, as("admin")); rec.Code != 404 {
		t.Errorf("no audit: %d", rec.Code)
	}
}
