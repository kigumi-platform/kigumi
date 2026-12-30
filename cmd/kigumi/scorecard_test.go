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

// kigumi scorecard show lists an entity's levels, and explain why its
// checks fail.
func TestScorecard(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	t.Setenv("TZ", "UTC")
	complete := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/_cap/scorecard.v1/scorecards":
			fmt.Fprint(w, `{"complete": true, "items": [
				{"ref": "scorecard.scorecard.kigumi:kigumi-system/ready", "title": "Production ready", "owner": "group:default/platform", "method": "checks", "unrated": "Not rated",
				 "levels": [{"id": "silver", "title": "Silver", "color": "silver"}, {"id": "gold", "title": "Gold", "color": "gold"}],
				 "checks": [{"id": "owner", "title": "Has an owner", "level": "silver", "weight": 1, "message": "Set spec.owner"},
				            {"id": "safe", "title": "Is safe\u001b[31m", "level": "gold", "weight": 1, "message": "Fix them", "url": "https://docs.example.com/safe"}]}]}`)
		case "/api/_cap/scorecard.v1/entities/component/default/checkout/results":
			fmt.Fprintf(w, `{"complete": %v, "items": [
				{"scorecard": "scorecard.scorecard.kigumi:kigumi-system/ready", "state": "rated", "level": "silver", "score": 50, "since": "2027-03-02T09:14:00Z",
				 "next": {"level": "gold", "checks": ["safe"]},
				 "checks": [{"id": "owner", "status": "pass"}, {"id": "safe", "status": "fail", "facts": [
				   {"name": "scan.critical", "value": 2, "observedAt": "2027-03-02T09:14:00Z", "url": "https://scan.example.com/1"},
				   {"name": "scan.key", "sensitive": true, "observedAt": "2027-03-02T09:14:00Z"}]}]},
				{"scorecard": "scorecard.scorecard.kigumi:team/gone", "state": "notEnoughData", "since": "2027-03-02T09:14:00Z", "checks": [{"id": "x", "status": "unknown", "reason": "no plugin offers it"}]}]}`, complete)
		case "/api/_cap/scorecard.v1/entities/system/shop/web/results":
			fmt.Fprint(w, `{"complete": true, "items": []}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error": {"code": "not_found", "message": "no such entity"}}`)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (int, string, string) {
		var out, errs bytes.Buffer
		code := scorecardCmd(context.Background(), append(args, "--server", srv.URL), &out, &errs)
		return code, out.String(), errs.String()
	}
	has := func(args []string, code int, wants ...string) {
		t.Helper()
		got, out, errs := run(args...)
		if got != code {
			t.Errorf("%v: exit %d, want %d: %s", args, got, code, errs)
		}
		for _, want := range wants {
			if !strings.Contains(out+errs, want) {
				t.Errorf("%v: no %q in\n%s%s", args, want, out, errs)
			}
		}
	}
	has([]string{"show", "checkout"}, 0, "Production ready                      Silver           50     1 of 2  Gold: Is safe[31m", "scorecard.scorecard.kigumi:team/gone  Not enough data")
	has([]string{"explain", "component:default/checkout", "--scorecard", "ready"}, 0,
		"Production ready: Silver, score 50\nTo reach Gold: Is safe", "FAILS       Is safe[31m (safe, for Gold)\n              Fix them\n              Read more: https://docs.example.com/safe",
		"scan.critical = 2, as of 2027-03-02", "https://scan.example.com/1", "scan.key = hidden")
	if _, out, _ := run("explain", "checkout"); strings.Contains(out, "Has an owner") || strings.Contains(out, "\x1b") || !strings.Contains(out, "no plugin offers it") {
		t.Errorf("explain:\n%s", out)
	}
	has([]string{"explain", "checkout", "--all"}, 0, "PASSES      Has an owner (owner, for Silver)")
	has([]string{"explain", "checkout", "--check", "owner"}, 0, "PASSES")
	has([]string{"explain", "checkout", "--check", "nope"}, 1, "no check nope")
	has([]string{"show", "checkout", "--scorecard", "kigumi-system/ready", "--json"}, 0, `"level": "silver"`, `"since"`)
	has([]string{"show", "checkout", "--scorecard", "nope"}, 1, "no result on scorecard nope")
	has([]string{"show", "system:shop/web"}, 0, "No scorecard is for system:shop/web.")
	has([]string{"show", "system:shop/web", "--json"}, 0, "[]")
	has([]string{"show", "nothing"}, 1, "no such entity")
	complete = false
	has([]string{"show", "checkout"}, 0, "still being worked out")
	for _, args := range [][]string{{}, {"show"}, {"show", "a", "b"}, {"show", "a b"}, {"show", "a", "--check", "x"}, {"set", "a"}} {
		has(args, 2)
	}
}
