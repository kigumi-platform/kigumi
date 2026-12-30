package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEndOfLife(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	complete := true
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		asked = append(asked, r.URL.RawQuery)
		switch {
		case r.URL.Path == "/api/end-of-life/entity" && q.Get("ref") == "component:default/checkout":
			fmt.Fprint(w, `{"entity": "component:default/checkout", "state": "ended", "known": false, "message": "One image has no SBOM.", "running": true, "images": [], "reported": [], "canListSoftware": false, "items": [
				{"software": "php", "title": "PHP\u001b[31m", "version": "7.4.33", "release": "7.4", "state": "ended", "until": "2026-12-01", "days": -29, "moveTo": "8.4", "environments": []},
				{"software": "node", "title": "Node.js", "version": "20.1", "state": "endingSoon", "until": "2026-12-31", "days": 1, "company": {"reason": "Moves in January"}, "environments": []},
				{"software": "openssl", "title": "OpenSSL", "version": "3", "state": "noEndAnnounced", "leftOut": "category", "environments": []}]}`)
		case r.URL.Path == "/api/end-of-life/overview" && q.Get("show") == "software" && q.Get("software") == "":
			// More than fits on a page.
			items := make([]string, 200)
			for i := range items {
				items[i] = fmt.Sprintf(`{"title": "PHP", "release": "%s.%d", "state": "ended", "until": "2026-12-01", "days": -29, "entities": 3, "owners": [{"ref": "group:default/shop"}], "teams": 4}`, q.Get("page"), i)
			}
			if q.Get("page") == "2" {
				items = items[:1]
			}
			fmt.Fprintf(w, `{"complete": %v, "list": {"total": 201, "items": [%s]}}`, complete, strings.Join(items, ","))
		case r.URL.Path == "/api/end-of-life/overview" && q.Get("show") == "entities":
			fmt.Fprint(w, `{"complete": true, "list": {"total": 1, "items": [{"ref": "component:default/checkout", "owner": {"ref": "group:default/shop"}, "state": "unknown", "known": false, "items": []}]}}`)
		case r.URL.Path == "/api/end-of-life/overview":
			fmt.Fprint(w, `{"complete": true, "list": {"total": 0, "items": []}}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error": {"code": "not_found", "message": "no such entity"}}`)
		}
	}))
	defer srv.Close()
	has := func(args []string, code int, wants ...string) {
		t.Helper()
		var out, errs bytes.Buffer
		if got := endOfLifeCmd(context.Background(), append(args, "--server", srv.URL), &out, &errs); got != code {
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
	}
	has([]string{"show", "checkout"}, 0, "component:default/checkout: Out of support\nOne image has no SBOM.", "2026-12-01 (29 days ago)  8.4", "2026-12-31 (in 1 day)", "your company's date: Moves in January", "doesn't count")
	has([]string{"show", "checkout", "--json"}, 0, `"moveTo": "8.4"`)
	has([]string{"show", "gone"}, 1, "no such entity")
	has([]string{"list"}, 0, "PHP 1.199", "PHP 2.0", "group:default/shop, 3 more")
	asked = nil
	has([]string{"list", "--entities", "--owner", "shop", "--within", "domain:default/pay", "--environment", "prod", "--state", "unknown"}, 0, "component:default/checkout  group:default/shop  Not known  -")
	if len(asked) != 1 || asked[0] != "environment=environment%3Adefault%2Fprod&limit=200&owner=group%3Adefault%2Fshop&page=1&show=entities&state=unknown&within=domain%3Adefault%2Fpay" {
		t.Errorf("asked %q", asked)
	}
	has([]string{"list", "--software", "none"}, 0, "Nothing found.")
	has([]string{"list", "--software", "none", "--json"}, 0, "[]")
	complete = false
	has([]string{"list"}, 0, "still being looked up")
	for _, args := range [][]string{{}, {"show"}, {"show", "a", "b"}, {"list", "a"}, {"list", "--state", "old"}, {"list", "--owner", "a b"}, {"set"}} {
		has(args, 2)
	}
}
