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
		{Name: "core.events.watch", Description: "See every event on the event hub, with its data, and who watches", Plugin: "kigumi"},
		{Name: "core.status.read", Description: "See every plugin's status in detail: conditions, errors, restarts and circuit breakers", Plugin: "kigumi"},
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

func TestTopicList(t *testing.T) {
	h, e := manySetup(t, failAuth{}) // user auth must not apply here
	for name, topics := range map[string][]manifest.NotificationTopic{
		"app":     {{ID: "run-failed", Title: "Run failed", Description: "A run of yours failed"}},
		"catalog": {{ID: "problems", Title: "Entity problems", Description: "Problems with entities you own"}, {ID: "leaked", Title: "Leaked", Description: "x", Required: true}},
	} {
		en, _ := e.reg.Get(name)
		en.Manifest = &manifest.Manifest{Name: name, Notifications: topics}
	}
	if rec := do(h, "GET", "/_kigumi/notification-topics", nil); rec.Code != 401 {
		t.Errorf("without a token: %d", rec.Code)
	}
	rec := do(h, "GET", "/_kigumi/notification-topics", bearer("other"))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct{ Items []declaredTopic }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	want := []declaredTopic{
		{Plugin: "app", NotificationTopic: manifest.NotificationTopic{ID: "run-failed", Title: "Run failed", Description: "A run of yours failed"}},
		{Plugin: "catalog", NotificationTopic: manifest.NotificationTopic{ID: "leaked", Title: "Leaked", Description: "x", Required: true}},
		{Plugin: "catalog", NotificationTopic: manifest.NotificationTopic{ID: "problems", Title: "Entity problems", Description: "Problems with entities you own"}},
	}
	if !reflect.DeepEqual(out.Items, want) {
		t.Errorf("items %+v", out.Items)
	}
	hdr := bearer("other")
	hdr["If-None-Match"] = rec.Header().Get("ETag")
	if rec := do(h, "GET", "/_kigumi/notification-topics", hdr); rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}
}
