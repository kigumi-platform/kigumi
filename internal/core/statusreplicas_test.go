package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/store"
)

// TestStatusOverReplicas: each replica answers the status of all, which
// names the one whose plugin is down.
func TestStatusOverReplicas(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{}, "a", "b")
	type status struct {
		Items []struct {
			Name, Status string
			Replicas     []struct{ Name, State string }
			Conditions   []struct{ Type, Status, Message string }
		}
		Core struct {
			Replicas   []struct{ Name, State string }
			Conditions []struct{ Type, Status, Reason, Message string }
		}
	}
	read := func(r *replica) (st status) {
		req := httptest.NewRequest("GET", "/_kigumi/status", nil)
		e, _ := r.reg.Get("one")
		req.Header.Set("Authorization", "Bearer "+e.Token)
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		json.Unmarshal(rec.Body.Bytes(), &st)
		return st
	}
	one := func(st status) string {
		for _, it := range st.Items {
			if it.Name == "one" {
				s := it.Status
				for _, r := range it.Replicas {
					s += " " + r.Name + ":" + r.State
				}
				return s
			}
		}
		return ""
	}
	for _, r := range rs {
		eventually(t, "both have it", func() bool { return one(read(r)) == "ready a:ready b:ready" })
		if st := read(r); len(st.Core.Replicas) != 2 || st.Core.Replicas[0].State != "ready" || st.Core.Replicas[1].State != "ready" {
			t.Errorf("replicas %+v", st.Core.Replicas)
		}
	}
	rs[1].Core.mu.Lock()
	p := rs[1].procs["one"]
	rs[1].Core.mu.Unlock()
	p.Stop(t.Context())
	eventually(t, "a answers that b's is down", func() bool { return one(read(rs[0])) == "degraded a:ready b:notReady" })
}
