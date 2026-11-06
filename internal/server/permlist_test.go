package server

import (
	"encoding/json"
	"reflect"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func TestPermissionList(t *testing.T) {
	h, e := manySetup(t, failAuth{}) // user auth must not apply here
	for name, perms := range map[string][]manifest.Permission{
		"app":     {{Name: "workflow.run.read", Description: "See runs", Resource: "catalog-entity"}, {Name: "app.settings.update", Description: "Change settings"}},
		"catalog": {{Name: "catalog.entity.read", Description: "Read entities", Resource: "catalog-entity"}},
	} {
		en, _ := e.reg.Get(name)
		en.Manifest = &manifest.Manifest{Name: name, Permissions: perms}
	}
	if rec := do(h, "GET", "/_kigumi/permissions", nil); rec.Code != 401 {
		t.Errorf("without a token: %d", rec.Code)
	}
	rec := do(h, "GET", "/_kigumi/permissions", bearer("other"))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct{ Items []declaredPermission }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	want := []declaredPermission{
		{Name: "app.settings.update", Description: "Change settings", Plugin: "app"},
		{Name: "catalog.entity.read", Description: "Read entities", Resource: "catalog-entity", Plugin: "catalog"},
		{Name: "plugin.access", Description: "Open the plugin: its pages and API", Resource: "plugin", Plugin: "kigumi"},
		{Name: "workflow.run.read", Description: "See runs", Resource: "catalog-entity", Plugin: "app"},
	}
	if !reflect.DeepEqual(out.Items, want) {
		t.Errorf("items %+v", out.Items)
	}
	tag := rec.Header().Get("ETag")
	hdr := bearer("other")
	hdr["If-None-Match"] = tag
	if rec := do(h, "GET", "/_kigumi/permissions", hdr); rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}
}
