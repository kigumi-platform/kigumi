package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

// A plugin gets its own connection only, and nobody else any.
func TestDatabaseEndpoint(t *testing.T) {
	env := accountSetup(t, accountsOn)
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: env.auth(), Database: func(_ context.Context, plugin string) (*PluginDatabase, error) {
		switch plugin {
		case "tokens":
			return &PluginDatabase{URL: "postgres://tokens@db/k", Migrate: "auto", MaxConnections: 5}, nil
		case "app":
			return nil, errors.New("the key file /secret/path is gone")
		}
		return nil, nil
	}})
	for token, want := range map[string]int{"": 401, "wrong": 401, "tok-tokens": 200, "tok-app": 503, "tok-basic": 404} {
		r := httptest.NewRequest("GET", databasePath, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		checkSpec("GET", databasePath, rec)
		if rec.Code != want || rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "/secret") {
			t.Errorf("%q: %d %v %s", token, rec.Code, rec.Header(), rec.Body)
		}
		var d PluginDatabase
		if json.Unmarshal(rec.Body.Bytes(), &d); want == 200 && (d.URL != "postgres://tokens@db/k" || d.MaxConnections != 5) {
			t.Errorf("%+v", d)
		}
	}
}
