package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurity(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	complete := true
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		asked = append(asked, r.URL.RawQuery)
		const counts = `"counts": {"fixNow": 1, "fixSoon": 0, "plan": 1, "later": 1, "late": 1, "accepted": 0}`
		switch path := strings.TrimPrefix(r.URL.Path, "/api/security"); {
		case path == "/entity" && q.Get("ref") == "component:default/checkout":
			fmt.Fprint(w, `{"entity": {"ref": "component:default/checkout", "state": "fixNow", `+counts+`, "scanned": false, "message": "One image wasn't scanned.", "canSeeProblems": true}, "images": 2, "steps": []}`)
		case path == "/entity" && q.Get("ref") == "component:default/other":
			fmt.Fprint(w, `{"entity": {"ref": "component:default/other", "state": "fixNow", `+counts+`, "scanned": true, "canSeeProblems": false}, "steps": []}`)
		case path == "/entity/problems" && q.Get("ref") == "component:default/checkout":
			fmt.Fprint(w, `{"total": 3, "items": [
				{"id": "CVE-2021-44228", "severity": "critical", "level": "fixNow", "due": "2026-12-28", "daysLeft": -3, "package": {"name": "log4j\u001b[31m", "version": "2.14.1", "fix": "2.17.1"}},
				{"id": "a-rule", "severity": "high", "level": "plan", "due": "2027-01-02", "daysLeft": 1, "path": "src/a.go", "line": 7},
				{"id": "CVE-2020-1", "severity": "low", "level": "later"}]}`)
		case path == "/overview" && q.Get("show") == "services":
			items := make([]string, 200) // more than fits on a page
			for i := range items {
				items[i] = fmt.Sprintf(`{"ref": "component:default/s%s-%d", "owner": {"ref": "group:default/shop"}, "state": "fixNow", %s, "nextDue": "2026-12-28"}`, q.Get("page"), i, counts)
			}
			if q.Get("page") == "2" {
				items = items[:1]
			}
			fmt.Fprintf(w, `{"complete": %v, "list": {"total": 201, "items": [%s]}}`, complete, strings.Join(items, ","))
		case path == "/overview" && q.Get("level") == "later":
			fmt.Fprint(w, `{"complete": true, "list": {"total": 0, "items": []}}`)
		case path == "/overview":
			fmt.Fprint(w, `{"complete": true, "list": {"total": 1, "items": [{"id": "CVE-2021-44228", "title": "Log4Shell", "severity": "critical", "level": "fixNow", "due": "2026-12-28", "entities": 12, "teams": 3, "fixable": true}]}}`)
		case path == "/problem" && q.Get("id") == "CVE-2021-44228":
			fmt.Fprint(w, `{"id": "CVE-2021-44228", "known": true, "complete": true, "problem": {"id": "CVE-2021-44228", "title": "Log4Shell", "severity": "critical", "level": "fixNow"},
				"counts": {"affected": 1, "accepted": 0, "free": 7, "notScanned": 2}, "list": {"total": 1, "items": [{"ref": "component:default/checkout", "items": [
				{"id": "CVE-2021-44228", "level": "fixNow", "due": "2026-12-31", "daysLeft": 0, "package": {"name": "log4j", "version": "2.14.1", "fix": "2.17.1"}}, {"id": "CVE-2021-44228", "level": "plan"}]}]}}`)
		case path == "/problem":
			fmt.Fprint(w, `{"id": "CVE-1", "known": false, "complete": true, "counts": {"affected": 0, "accepted": 0, "free": 9, "notScanned": 1}, "list": {"total": 0, "items": []}}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error": {"code": "not_found", "message": "no such entity"}}`)
		}
	}))
	defer srv.Close()
	has := func(args []string, code int, wants ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if got := run(append(append([]string{"security"}, args...), "--server", srv.URL), &out, &errs); got != code {
			t.Errorf("%v: exit %d, want %d: %s", args, got, code, errs.String())
		}
		for _, want := range wants {
			if !strings.Contains(out.String()+errs.String(), want) {
				t.Errorf("%v: no %q in\n%s%s", args, want, out.String(), errs.String())
			}
		}
		if strings.Contains(out.String(), "\x1b") {
			t.Errorf("%v: an escape reached the terminal", args)
		}
		return out.String()
	}
	out := has([]string{"show", "checkout"}, 0, "component:default/checkout: Fix now\nOne image wasn't scanned.\n1 to fix now, 0 to fix soon, 1 to plan, 1 for later. 1 late.", "2.14.1  2.17.1  2026-12-28 (3 days late)", "src/a.go:7", "2027-01-02 (in 1 day)", "1 for later: list them with --all.")
	if strings.Contains(out, "CVE-2020-1") {
		t.Errorf("what can wait is listed: %s", out)
	}
	has([]string{"show", "checkout", "--all"}, 0, "CVE-2020-1")
	has([]string{"show", "checkout", "--json"}, 0, `"problems": [`, `"CVE-2020-1"`, `"images": 2`)
	has([]string{"show", "other"}, 0, "1 to fix now", "You don't have permission to see which problems these are.")
	has([]string{"show", "gone"}, 1, "no such entity")
	has([]string{"list"}, 0, "component:default/s1-199", "component:default/s2-0", "group:default/shop  Fix now  1")
	asked = nil
	has([]string{"list", "--problems", "--owner", "shop", "--within", "domain:default/pay", "--environment", "prod", "--level", "fixNow", "--late"}, 0, "CVE-2021-44228  Fix now  critical  2026-12-28  12", "yes  Log4Shell")
	if len(asked) != 1 || asked[0] != "environment=environment%3Adefault%2Fprod&late=true&level=fixNow&limit=200&owner=group%3Adefault%2Fshop&page=1&show=problems&within=domain%3Adefault%2Fpay" {
		t.Errorf("asked %q", asked)
	}
	has([]string{"list", "--problems", "--level", "later"}, 0, "Nothing found.")
	has([]string{"list", "--problems", "--level", "later", "--json"}, 0, "[]")
	complete = false
	has([]string{"list"}, 0, "still being worked out")
	has([]string{"problem", "CVE-2021-44228"}, 0, "CVE-2021-44228: Fix now, severity critical\nLog4Shell\n1 has it", "7 are free of it", "2 aren't fully scanned", "log4j 2.14.1 and 1 more  2.17.1  2026-12-31 (today)")
	has([]string{"problem", "CVE-2021-44228", "--json"}, 0, `"affected": 1`, `"total": 1`)
	has([]string{"problem", "CVE-1"}, 0, "CVE-1\n0 have it")
	for _, args := range [][]string{{}, {"show"}, {"show", "a", "b"}, {"list", "a"}, {"list", "--state", "old"}, {"list", "--level", "plan"}, {"list", "--problems", "--level", "old"}, {"list", "--problems", "--state", "plan"},
		{"list", "--owner", "a b"}, {"problem"}, {"problem", "x", "--among", "all"}, {"set"}} {
		has(args, 2)
	}
}
