package manifest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

const specExample = `
apiVersion: kigumi/v1
name: catalog-fs
version: 0.1.0
description: Catalog backed by YAML files on disk

provides:
  - catalog.v1
requires: []

mount: /catalog                       # default; user may override

runtime:
  localFs: true                       # needs the host filesystem; managed mode only by default

ui:
  entry: /                            # path under mount that serves the UI
  nav:
    label: Catalog
    icon: list
    order: 10

telemetry:
  metrics: {prefix: catalog_fs}       # serves GET /_kigumi/metrics

configSchema:                         # JSON Schema
  type: object
  properties:
    root: { type: string, default: ./services }
  required: [root]
`

func mustParse(t *testing.T, s string) *Manifest {
	t.Helper()
	m, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return m
}

func TestSpecExample(t *testing.T) {
	m := mustParse(t, specExample)
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if m.Name != "catalog-fs" || m.Version != "0.1.0" || m.Mount != "/catalog" || !m.Runtime.LocalFS || !m.ServesMetrics() || m.OwnMetrics("x") != "catalog_fs" {
		t.Errorf("unexpected fields: %+v", m)
	}
	if !reflect.DeepEqual(m.Provides, []string{"catalog.v1"}) || len(m.Requires) != 0 {
		t.Errorf("provides/requires = %v / %v", m.Provides, m.Requires)
	}
	if m.UI == nil || m.UI.Entry != "/" || m.UI.Nav == nil || *m.UI.Nav != (Nav{Label: "Catalog", Icon: "list", Order: 10}) {
		t.Errorf("ui = %+v", m.UI)
	}
}

func TestParseJSON(t *testing.T) {
	m := mustParse(t, `{"apiVersion":"kigumi/v1","name":"hello","version":"1.0.0","provides":["hello.v1"],
		"ui":{"nav":{"label":"Hello","order":3}},
		"configSchema":{"type":"object","properties":{"n":{"type":"integer","default":2}}}}`)
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if m.UI.Entry != "/" {
		t.Errorf("ui.entry = %q, want default /", m.UI.Entry)
	}
	if m.ServesMetrics() {
		t.Error("metrics without the key")
	}
	got, err := m.ResolveConfig(nil)
	if err != nil || !reflect.DeepEqual(got, map[string]any{"n": float64(2)}) {
		t.Errorf("ResolveConfig = %v, %v", got, err)
	}
}

func TestParseIgnoresUnknownKeys(t *testing.T) {
	m := mustParse(t, "apiVersion: kigumi/v1\nname: a\nversion: \"1\"\nfuture: {x: 1}\n")
	if err := m.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Parse([]byte("name: [unterminated")); err == nil {
		t.Error("want error for malformed input")
	}
}

func TestParseAuth(t *testing.T) {
	m := mustParse(t, "apiVersion: kigumi/v1\nname: p\nversion: \"1\"\nprovides: [auth.v1]\nauth:\n  label: Acme\n  cookies: [kigumi_oidc]\n  anonymous: true\n")
	if m.Auth == nil || m.Auth.Label != "Acme" || len(m.Auth.Cookies) != 1 || m.Auth.Cookies[0] != "kigumi_oidc" || !m.Auth.Anonymous {
		t.Fatalf("auth = %+v", m.Auth)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseNoUIKeepsNil(t *testing.T) {
	if m := mustParse(t, "name: a\n"); m.UI != nil {
		t.Errorf("UI = %+v, want nil", m.UI)
	}
}

func TestLoadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "plugin.yml")
	if err := os.WriteFile(p, []byte(specExample), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadFile(p)
	if err != nil || m.Name != "catalog-fs" {
		t.Fatalf("LoadFile = %+v, %v", m, err)
	}
	if _, err := LoadFile(filepath.Join(t.TempDir(), "missing.yml")); err == nil {
		t.Error("want error for missing file")
	}
	bad := filepath.Join(t.TempDir(), "bad.yml")
	_ = os.WriteFile(bad, []byte("name: [x"), 0o600)
	if _, err := LoadFile(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("want error naming %s, got %v", bad, err)
	}
}

func valid() *Manifest {
	return &Manifest{APIVersion: "kigumi/v1", Name: "ok", Version: "1"}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Manifest)
		want   string // substring of error; "" means valid
	}{
		{"valid minimal", func(*Manifest) {}, ""},
		{"bad apiVersion", func(m *Manifest) { m.APIVersion = "kigumi/v2" }, `apiVersion: must be "kigumi/v1"`},
		{"empty name", func(m *Manifest) { m.Name = "" }, "name: must match"},
		{"bad name", func(m *Manifest) { m.Name = "Bad_Name" }, "name: must match"},
		{"reserved name", func(m *Manifest) { m.Name = "kigumi" }, `name: "kigumi" is reserved`},
		{"empty version", func(m *Manifest) { m.Version = "" }, "version: is required"},
		{"title ok", func(m *Manifest) { m.Title = "Workflow runs" }, ""},
		{"title too long", func(m *Manifest) { m.Title = strings.Repeat("x", 41) }, "title: must be at most 40"},
		{"title padded", func(m *Manifest) { m.Title = " Runs" }, "title: must be at most 40"},
		{"bad provides", func(m *Manifest) { m.Provides = []string{"catalog"} }, "provides[0]: must match"},
		{"bad requires", func(m *Manifest) { m.Requires = []string{"ok.v1", "X.v1"} }, "requires[1]: must match"},
		{"duplicate provides", func(m *Manifest) { m.Provides = []string{"a.v1", "b.v1", "a.v1"} }, `provides[2]: duplicate capability "a.v1"`},
		{"provides and requires", func(m *Manifest) {
			m.Provides = []string{"a.v1"}
			m.Requires = []string{"a.v1"}
		}, `"a.v1" is in both provides and requires: only a many-provider capability may be both`},
		{"bad optional", func(m *Manifest) { m.Optional = []string{"ok.v1", "X.v1"} }, "optional[1]: must match"},
		{"duplicate optional", func(m *Manifest) { m.Optional = []string{"a.v1", "a.v1"} }, `optional[1]: duplicate capability "a.v1"`},
		{"optional and requires", func(m *Manifest) {
			m.Requires = []string{"a.v1"}
			m.Optional = []string{"a.v1"}
		}, `"a.v1" is in both requires and optional`},
		{"optional and provides", func(m *Manifest) {
			m.Provides = []string{"a.v1"}
			m.Optional = []string{"a.v1"}
		}, `"a.v1" is in both provides and optional`},
		{"optional ok", func(m *Manifest) { m.Optional = []string{"permission.v1"} }, ""},
		{"metrics prefix", func(m *Manifest) { m.Telemetry = metricsPrefix("workflow_dagu") }, ""},
		{"metrics prefix of a shared family", func(m *Manifest) { m.Telemetry = metricsPrefix("workflow") }, `telemetry.metrics.prefix: metrics prefix "workflow" could name workflow.v1`},
		{"metrics prefix reserved", func(m *Manifest) { m.Telemetry = metricsPrefix("kigumi_x") }, `could name core's metrics (kigumi_*)`},
		{"bad metrics prefix", func(m *Manifest) { m.Telemetry = metricsPrefix("Work-flow") }, "is not lower-case words joined by _"},
		{"many-provider in provides and requires", func(m *Manifest) {
			m.Provides = []string{"calendar-source.v1"}
			m.Requires = []string{"calendar-source.v1"}
		}, ""},
		{"many-provider in provides and optional", func(m *Manifest) {
			m.Provides = []string{"calendar-source.v1"}
			m.Optional = []string{"calendar-source.v1"}
		}, ""},
		{"single-provider in provides and optional", func(m *Manifest) {
			m.Provides = []string{"catalog.v1"}
			m.Optional = []string{"catalog.v1"}
		}, `"catalog.v1" is in both provides and optional: only a many-provider capability may be both`},
		{"permissions ok", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.runs.read", Description: "See runs", Resource: "catalog-entity"}, {Name: "ok.things.create", Description: "Create"},
				{Name: "ok.runs.manage", Description: "Manage runs", Resource: "catalog-entity", Implies: []string{"ok.runs.read"}}}
		}, ""},
		{"delegation ok", func(m *Manifest) {
			m.Requires = []string{"catalog.v1"}
			m.Optional = []string{"workflow.v1"}
			m.Delegation = map[string][]string{"catalog.v1": {"catalog.entity.read"}, "workflow.v1": {}}
		}, ""},
		{"delegation of a capability not used", func(m *Manifest) { m.Delegation = map[string][]string{"catalog.v1": {"catalog.entity.read"}} },
			"delegation.catalog.v1: not a capability the plugin requires or uses"},
		{"delegation of another contract's permission", func(m *Manifest) {
			m.Requires = []string{"catalog.v1"}
			m.Delegation = map[string][]string{"catalog.v1": {"workflow.run.start"}}
		}, `delegation.catalog.v1[0]: "workflow.run.start" is not one of catalog.v1's permissions`},
		{"delegation duplicate", func(m *Manifest) {
			m.Requires = []string{"catalog.v1"}
			m.Delegation = map[string][]string{"catalog.v1": {"catalog.entity.read", "catalog.entity.read"}}
		}, `delegation.catalog.v1[1]: duplicate permission "catalog.entity.read"`},
		{"permission bad name", func(m *Manifest) { m.Permissions = []Permission{{Name: "Workflow", Description: "x"}} }, "permissions[0].name: must be <area>.<resource>.<verb>"},
		{"permission two segments", func(m *Manifest) { m.Permissions = []Permission{{Name: "x.manage", Description: "x"}} }, "permissions[0].name: must be <area>.<resource>.<verb>"},
		{"permission duplicate", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.b.read", Description: "x"}, {Name: "ok.b.read", Description: "y"}}
		}, `permissions[1].name: duplicate permission "ok.b.read"`},
		{"permission no description", func(m *Manifest) { m.Permissions = []Permission{{Name: "ok.b.read"}} }, "permissions[0].description: must be 1 to 200"},
		{"permission of another", func(m *Manifest) { m.Permissions = []Permission{{Name: "other.b.read", Description: "x"}} }, "permissions[0].name: must start with ok., the plugin's name"},
		{"permission of core", func(m *Manifest) {
			m.Name = "core"
			m.Permissions = []Permission{{Name: "core.b.read", Description: "x"}}
		}, "permissions[0].name: core. permissions are core's"},
		{"permission of a contract", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "workflow.run.read", Description: "x", Resource: "catalog-entity"}}
		}, "permissions[0].name: workflow.run.read is workflow.v1's, declared by its contract"},
		{"implies unknown", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.b.manage", Description: "x", Implies: []string{"ok.b.read"}}}
		}, `permissions[0].implies[0]: "ok.b.read" is not another of the plugin's permissions`},
		{"implies itself", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.b.manage", Description: "x", Implies: []string{"ok.b.manage"}}}
		}, "permissions[0].implies[0]"},
		{"implies another resource", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.b.manage", Description: "x", Implies: []string{"ok.b.read"}}, {Name: "ok.b.read", Description: "x", Resource: "catalog-entity"}}
		}, "permissions[0].implies[0]: ok.b.read is on another resource"},
		{"implies circle", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.a.manage", Description: "x", Implies: []string{"ok.b.manage"}}, {Name: "ok.b.manage", Description: "x", Implies: []string{"ok.a.manage"}}}
		}, "permissions: implies goes round in a circle: ok.a.manage → ok.b.manage → ok.a.manage"},
		{"header ok", func(m *Manifest) {
			m.Provides = []string{"inbox.v1"}
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "inbox", Label: "Notifications", Path: "/", Icon: "bell", Panel: "inbox.v1"}}}
		}, ""},
		{"header too many", func(m *Manifest) {
			it := HeaderItem{ID: "a", Label: "A", Path: "/", Icon: "bell"}
			m.UI = &UI{Entry: "/", Header: []HeaderItem{it, it, it}}
		}, "ui.header: at most 2 items"},
		{"header duplicate", func(m *Manifest) {
			it := HeaderItem{ID: "a", Label: "A", Path: "/", Icon: "bell"}
			m.UI = &UI{Entry: "/", Header: []HeaderItem{it, it}}
		}, `ui.header[1].id: duplicate item "a"`},
		{"header no icon", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "/"}}}
		}, "ui.header[0].icon: is required"},
		{"header bad path", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "x", Icon: "bell"}}}
		}, "ui.header[0].path:"},
		{"badges", func(m *Manifest) {
			m.Provides = []string{"badge.v1"}
			m.Badges = []Badge{{ID: "running", Scope: "entity", Title: "Runs in progress"}, {ID: "mine", Scope: "global", Title: "Mine"}}
			m.UI = &UI{Entry: "/", Nav: &Nav{Label: "A", Badge: "mine"}}
		}, ""},
		{"badges without badge.v1", func(m *Manifest) {
			m.Badges = []Badge{{ID: "running", Scope: "entity", Title: "Runs"}}
		}, "badges: the plugin must provide badge.v1"},
		{"badge bad id", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "Run", Scope: "entity", Title: "Runs"}}
		}, "badges[0].id: must match"},
		{"badge duplicate", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "a", Scope: "entity", Title: "A"}, {ID: "a", Scope: "global", Title: "A"}}
		}, `badges[1].id: duplicate badge "a"`},
		{"badge bad scope", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "a", Scope: "page", Title: "A"}}
		}, "badges[0].scope: must be entity or global"},
		{"badge no title", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "a", Scope: "entity"}}
		}, "badges[0].title: must be 1 to 40"},
		{"nav badge not declared", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Nav: &Nav{Label: "A", Badge: "mine"}}
		}, "ui.nav.badge: must be the id of one of the plugin's global badges"},
		{"nav badge about an entity", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "running", Scope: "entity", Title: "Runs"}}
			m.UI = &UI{Entry: "/", Nav: &Nav{Label: "A", Badge: "running"}}
		}, "ui.nav.badge: must be the id of one of the plugin's global badges"},
		{"header badge", func(m *Manifest) {
			m.Provides, m.Badges = []string{"badge.v1"}, []Badge{{ID: "unread", Scope: "global", Title: "Unread"}}
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "/", Icon: "bell", Badge: "unread"}}}
		}, ""},
		{"header badge not declared", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "/", Icon: "bell", Badge: "unread"}}}
		}, "ui.header[0].badge: must be the id of one of the plugin's global badges"},
		{"header panel not provided", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "/", Icon: "bell", Panel: "inbox.v1"}}}
		}, "ui.header[0].panel: must be a capability the plugin provides"},
		{"header unknown permission", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Header: []HeaderItem{{ID: "a", Label: "A", Path: "/", Icon: "bell", Permission: "x.y"}}}
		}, "ui.header[0].permission: must be a global permission"},
		{"topic ok", func(m *Manifest) {
			m.Notifications = []NotificationTopic{{ID: "token-expiring", Title: "Token expiring", Description: "x", Required: true}}
		}, ""},
		{"topic bad id", func(m *Manifest) {
			m.Notifications = []NotificationTopic{{ID: "Expiring", Title: "x", Description: "x"}}
		}, "notifications[0].id: must match"},
		{"topic duplicate", func(m *Manifest) {
			m.Notifications = []NotificationTopic{{ID: "a", Title: "x", Description: "x"}, {ID: "a", Title: "y", Description: "y"}}
		}, `notifications[1].id: duplicate topic "a"`},
		{"topic no title", func(m *Manifest) { m.Notifications = []NotificationTopic{{ID: "a", Description: "x"}} }, "notifications[0].title: must be 1 to 60"},
		{"topic no description", func(m *Manifest) { m.Notifications = []NotificationTopic{{ID: "a", Title: "x"}} }, "notifications[0].description: must be 1 to 200"},
		{"events ok", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.thing.changed.v1", Description: "x", Visibility: "browser",
				Schema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}}},
				Subscribes: []string{"catalog.*", "ok.thing.changed.v1"}}
		}, ""},
		{"event type unversioned", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.thing.changed", Description: "x"}}}
		}, "events.publishes[0].type: must match"},
		{"event type of another plugin", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "catalog.entity.changed.v1", Description: "x"}}}
		}, "events.publishes[0].type: must start with the plugin's name, ok."},
		{"event type duplicate", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x"}, {Type: "ok.a.v1", Description: "y"}}}
		}, `events.publishes[1].type: duplicate type "ok.a.v1"`},
		{"event no description", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1"}}}
		}, "events.publishes[0].description: must be 1 to 200"},
		{"event bad visibility", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x", Visibility: "everyone"}}}
		}, "events.publishes[0].visibility: must be plugins or browser"},
		{"event bad schema", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x", Schema: map[string]any{"type": 5}}}}
		}, "events.publishes[0].schema:"},
		{"event export ok", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.thing.read", Description: "See things", Resource: "catalog-entity"}}
			m.Events = &Events{Publishes: []EventType{
				{Type: "ok.a.v1", Description: "x", Export: &spec.EventExport{Entities: "subject"}},
				{Type: "ok.b.v1", Description: "x", Export: &spec.EventExport{Entities: "subject", Permission: "ok.thing.read"}},
				{Type: "ok.c.v1", Description: "x", Export: &spec.EventExport{Entities: "data.refs", Permission: "workflow.run.read"},
					Schema: map[string]any{"type": "object", "properties": map[string]any{"refs": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}}},
			}}
		}, ""},
		{"event export unknown field", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x", Export: &spec.EventExport{Entities: "data.nope"}}}}
		}, "events.publishes[0].export.entities: data.nope must be a text field"},
		{"event export global permission", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.thing.manage", Description: "Manage things"}}
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x", Export: &spec.EventExport{Entities: "subject", Permission: "ok.thing.manage"}}}}
		}, "events.publishes[0].export.permission: ok.thing.manage is not checked on catalog entities"},
		{"event schema refers out", func(m *Manifest) {
			m.Events = &Events{Publishes: []EventType{{Type: "ok.a.v1", Description: "x", Schema: map[string]any{"$ref": "file:///etc/passwd"}}}}
		}, "events.publishes[0].schema:"},
		{"provides a contract's event type", func(m *Manifest) {
			m.Provides = []string{"workflow.v1"}
			m.Events = &Events{Provides: []string{"workflow.run.changed.v1"}}
		}, ""},
		{"provides an event type of a capability it does not provide", func(m *Manifest) {
			m.Events = &Events{Provides: []string{"workflow.run.changed.v1"}}
		}, "events.provides[0]: workflow.run.changed.v1 is workflow.v1's, which the plugin does not provide"},
		{"provides no contract's type", func(m *Manifest) {
			m.Provides = []string{"workflow.v1"}
			m.Events = &Events{Provides: []string{"workflow.run.gone.v1"}}
		}, `events.provides[0]: "workflow.run.gone.v1" is not an event type any contract declares`},
		{"provides duplicate", func(m *Manifest) {
			m.Provides = []string{"workflow.v1"}
			m.Events = &Events{Provides: []string{"workflow.run.changed.v1", "workflow.run.changed.v1"}}
		}, `events.provides[1]: duplicate "workflow.run.changed.v1"`},
		{"publishes a contract's event type as its own", func(m *Manifest) {
			m.Name = "workflow"
			m.Provides = []string{"workflow.v1"}
			m.Events = &Events{Publishes: []EventType{{Type: "workflow.run.changed.v1", Description: "x"}}}
		}, "events.publishes[0].type: workflow.run.changed.v1 is workflow.v1's, declared by its contract: list it in events.provides"},
		{"subscribe everything", func(m *Manifest) { m.Events = &Events{Subscribes: []string{"*"}} }, "events.subscribes[0]: must be an event type or a prefix"},
		{"subscribe bad prefix", func(m *Manifest) { m.Events = &Events{Subscribes: []string{"Catalog.*"}} }, "events.subscribes[0]: must be"},
		{"subscribe duplicate", func(m *Manifest) { m.Events = &Events{Subscribes: []string{"a.*", "a.*"}} }, `events.subscribes[1]: duplicate "a.*"`},
		{"permission bad resource", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.b.read", Description: "x", Resource: "Entity"}}
		}, "permissions[0].resource: must match"},
		{"too many permissions", func(m *Manifest) {
			for i := range 65 {
				m.Permissions = append(m.Permissions, Permission{Name: fmt.Sprintf("a.p%d", i), Description: "x"})
			}
		}, "permissions: at most 64"},
		{"mount relative", func(m *Manifest) { m.Mount = "x" }, "mount: must start with /"},
		{"mount root", func(m *Manifest) { m.Mount = "/" }, "mount: must not be /"},
		{"mount trailing slash", func(m *Manifest) { m.Mount = "/x/" }, "mount: must not end with /"},
		{"mount reserved", func(m *Manifest) { m.Mount = "/api/x" }, "mount: must not be on or under reserved prefix /api"},
		{"mount ok", func(m *Manifest) { m.Mount = "/x" }, ""},
		{"auth provider without auth", func(m *Manifest) { m.Provides = []string{"auth.v1"} }, "auth: is required for auth.v1 providers"},
		{"auth without auth.v1", func(m *Manifest) { m.Auth = &Auth{Label: "x"} }, "auth: is only allowed for auth.v1 providers"},
		{"auth ok", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "Sign in with Acme SSO", Cookies: []string{"kigumi_oidc", "__Host-s.1"}, Anonymous: true}
		}, ""},
		{"auth no cookies ok", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: strings.Repeat("é", 64)}
		}, ""},
		{"auth empty label", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{}
		}, "auth.label: must be 1 to 64 characters"},
		{"auth long label", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: strings.Repeat("x", 65)}
		}, "auth.label: must be 1 to 64 characters"},
		{"auth too many cookies", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Cookies: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}
		}, "auth.cookies: at most 8 cookie names"},
		{"auth bad cookie name", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Cookies: []string{"ok", "a=b"}}
		}, `auth.cookies[1]: "a=b" is not a valid cookie name`},
		{"auth empty cookie name", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Cookies: []string{""}}
		}, `auth.cookies[0]: "" is not a valid cookie name`},
		{"auth cookie with space", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Cookies: []string{"a b"}}
		}, "is not a valid cookie name"},
		{"auth duplicate cookie", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Cookies: []string{"s", "t", "s"}}
		}, `auth.cookies[2]: duplicate cookie name "s"`},
		{"auth sessions core", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore}
			m.UI = &UI{Entry: "/login"}
		}, ""},
		{"auth sessions core without a sign-in page", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore}
		}, "auth.sessions: core needs a sign-in page"},
		{"auth sessions core with login false", func(m *Manifest) {
			no := false
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore, Login: &no}
			m.UI = &UI{Entry: "/login"}
		}, "auth.sessions: core needs a sign-in page"},
		{"auth login false", func(m *Manifest) {
			no := false
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Login: &no}
			m.UI = &UI{Entry: "/"}
		}, ""},
		{"auth revalidate", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore, Revalidate: "30s"}
			m.UI = &UI{Entry: "/login"}
		}, ""},
		{"auth revalidate too often", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore, Revalidate: "1s"}
			m.UI = &UI{Entry: "/login"}
		}, "auth.revalidate: must be a Go duration from 10s to 24h0m0s"},
		{"auth revalidate without core sessions", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Revalidate: "30s"}
		}, "auth.revalidate: is only for auth.sessions: core"},
		{"auth logout", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: SessionsCore, Logout: true}
			m.UI = &UI{Entry: "/login"}
		}, ""},
		{"auth logout without core sessions", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Logout: true}
		}, "auth.logout: is only for auth.sessions: core"},
		{"auth sessions unknown", func(m *Manifest) {
			m.Provides = []string{"auth.v1"}
			m.Auth = &Auth{Label: "x", Sessions: "mine"}
		}, `auth.sessions: must be "core" or left out`},
		{"ui entry relative", func(m *Manifest) { m.UI = &UI{Entry: "app"} }, "ui.entry: must start with /"},
		{"ui entry ok", func(m *Manifest) { m.UI = &UI{Entry: "/app"} }, ""},
		{"ui logout ok", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/logout"} }, ""},
		{"public ok", func(m *Manifest) { m.Public = []string{"/assets/", "/logo.svg"} }, ""},
		{"public mount", func(m *Manifest) { m.Public = []string{"/"} }, "public[0]: must name a path below the mount"},
		{"public double slash", func(m *Manifest) { m.Public = []string{"//"} }, "public[0]: must name a path below the mount"},
		{"public relative", func(m *Manifest) { m.Public = []string{"assets/"} }, "public[0]: must start with /"},
		{"public dotdot", func(m *Manifest) { m.Public = []string{"/a/../"} }, "public[0]: must not contain empty or dot segments"},
		{"public too many", func(m *Manifest) { m.Public = []string{"/a", "/b", "/c", "/d", "/e", "/f", "/g", "/h", "/i"} }, "public: at most 8 paths"},
		{"ui logout root ok", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/"} }, ""},
		{"ui logout relative", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "logout"} }, "ui.logout: must start with /"},
		{"ui logout query", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/a?b"} }, "ui.logout: must not contain ? or #"},
		{"ui logout fragment", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/a#b"} }, "ui.logout: must not contain ? or #"},
		{"ui logout empty segment", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "//x"} }, "ui.logout: must not contain empty or dot segments"},
		{"ui logout dotdot", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/a/../b"} }, "ui.logout: must not contain empty or dot segments"},
		{"api openapi ok", func(m *Manifest) { m.API = &API{OpenAPI: "/openapi.json"} }, ""},
		{"api openapi missing", func(m *Manifest) { m.API = &API{} }, "api.openapi: must start with /"},
		{"api openapi query", func(m *Manifest) { m.API = &API{OpenAPI: "/o?x"} }, "api.openapi: must not contain ? or #"},
		{"api openapi dotdot", func(m *Manifest) { m.API = &API{OpenAPI: "/a/../b"} }, "api.openapi: must not contain empty or dot segments"},
		{"ui logout dot", func(m *Manifest) { m.UI = &UI{Entry: "/", Logout: "/a/./b"} }, "ui.logout: must not contain empty or dot segments"},
		{"nav without label", func(m *Manifest) { m.UI = &UI{Entry: "/", Nav: &Nav{}} }, "ui.nav.label: is required"},
		{"menu ok", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.admin.manage", Description: "d"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{
				{Label: "API tokens", Path: "/tokens", Icon: "key"},
				{Label: "All tokens", Path: "/admin", Section: MenuAdmin, Permission: "ok.admin.manage"},
			}}
		}, ""},
		{"menu no label", func(m *Manifest) { m.UI = &UI{Entry: "/", Menu: []MenuItem{{Path: "/a"}}} }, "ui.menu[0].label: must be 1 to 40 characters"},
		{"menu label spaces", func(m *Manifest) { m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: " a", Path: "/a"}}} }, "ui.menu[0].label:"},
		{"menu path", func(m *Manifest) { m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "a"}}} }, "ui.menu[0].path: must start with /"},
		{"menu section", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", Section: "nav"}}}
		}, "ui.menu[0].section: must be one of account, admin, help"},
		{"menu icon", func(m *Manifest) { m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", Icon: "Key"}}} }, "ui.menu[0].icon:"},
		{"menu core permission ok", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "Events", Path: "/events", Section: MenuAdmin, Permission: CoreEventsWatch},
				{Label: "Sessions", Path: "/s", Section: MenuAdmin, AnyPermission: []string{CoreSessionsManage, CoreEventsWatch}}}}
		}, ""},
		{"menu any permission ok", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.a.read", Description: "d"}, {Name: "ok.b.read", Description: "d"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", AnyPermission: []string{"ok.a.read", "ok.b.read"}}}}
		}, ""},
		{"menu any permission and permission", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.a.read", Description: "d"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", Permission: "ok.a.read", AnyPermission: []string{"ok.a.read"}}}}
		}, "ui.menu[0]: set permission or anyPermission, not both"},
		{"menu any permission empty", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", AnyPermission: []string{}}}}
		}, "ui.menu[0].anyPermission: must have 1 to 8 permissions"},
		{"menu any permission unlisted", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.a.read", Description: "d"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", AnyPermission: []string{"ok.a.read", "ok.b.read"}}}}
		}, "ui.menu[0].anyPermission[1]: must be a global permission listed in permissions"},
		{"menu any permission duplicate", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "ok.a.read", Description: "d"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", AnyPermission: []string{"ok.a.read", "ok.a.read"}}}}
		}, `ui.menu[0].anyPermission[1]: duplicate permission "ok.a.read"`},
		{"menu permission unlisted", func(m *Manifest) {
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", Permission: "ok.admin.manage"}}}
		}, "ui.menu[0].permission: must be a global permission listed in permissions"},
		{"menu permission with resource", func(m *Manifest) {
			m.Permissions = []Permission{{Name: "x.read", Description: "d", Resource: "thing"}}
			m.UI = &UI{Entry: "/", Menu: []MenuItem{{Label: "a", Path: "/a", Permission: "x.read"}}}
		}, "ui.menu[0].permission:"},
		{"menu too many", func(m *Manifest) {
			m.UI = &UI{Entry: "/"}
			for i := range 9 {
				m.UI.Menu = append(m.UI.Menu, MenuItem{Label: "a", Path: fmt.Sprintf("/a%d", i)})
			}
		}, "ui.menu: at most 8 items"},
		{"schema does not compile", func(m *Manifest) {
			m.ConfigSchema = map[string]any{"type": "bogus"}
		}, "configSchema:"},
		{"schema ok", func(m *Manifest) {
			m.ConfigSchema = map[string]any{"type": "object"}
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := valid()
			tt.mutate(m)
			err := m.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestValidateCollectsAllProblems(t *testing.T) {
	m := &Manifest{Name: "BAD", Mount: "x"}
	err := m.Validate()
	if err == nil {
		t.Fatal("want error")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 4 { // apiVersion, name, version, mount
		t.Errorf("want 4 lines, got %d:\n%v", len(lines), err)
	}
}

func TestDefaultMount(t *testing.T) {
	m := &Manifest{Name: "foo"}
	if got := m.DefaultMount(); got != "/foo" {
		t.Errorf("got %q", got)
	}
	m.Mount = "/bar"
	if got := m.DefaultMount(); got != "/bar" {
		t.Errorf("got %q", got)
	}
}

func schemaManifest(t *testing.T, schema string) *Manifest {
	t.Helper()
	return mustParse(t, "apiVersion: kigumi/v1\nname: p\nversion: \"1\"\nconfigSchema:\n"+indent(schema))
}

func indent(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.Trim(s, "\n"), "\n") {
		b.WriteString("  " + l + "\n")
	}
	return b.String()
}

func TestResolveConfigDefaults(t *testing.T) {
	const schema = `
type: object
properties:
  root: { type: string, default: ./services }
  port: { type: integer, default: 8080 }
  db:
    type: object
    properties:
      host: { type: string, default: localhost }
      pool: { type: integer, default: 5 }
    default: {}
`
	tests := []struct {
		name string
		in   map[string]any
		want map[string]any
	}{
		{"nil input", nil, map[string]any{
			"root": "./services", "port": float64(8080),
			"db": map[string]any{"host": "localhost", "pool": float64(5)},
		}},
		{"present value kept", map[string]any{"root": "/data", "port": 9000}, map[string]any{
			"root": "/data", "port": float64(9000),
			"db": map[string]any{"host": "localhost", "pool": float64(5)},
		}},
		{"present zero value kept", map[string]any{"port": 0, "root": ""}, map[string]any{
			"root": "", "port": float64(0),
			"db": map[string]any{"host": "localhost", "pool": float64(5)},
		}},
		{"nested partial", map[string]any{"db": map[string]any{"host": "db.internal"}}, map[string]any{
			"root": "./services", "port": float64(8080),
			"db": map[string]any{"host": "db.internal", "pool": float64(5)},
		}},
	}
	m := schemaManifest(t, schema)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := m.ResolveConfig(tt.in)
			if err != nil {
				t.Fatalf("ResolveConfig: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestResolveConfigDoesNotMutateInput(t *testing.T) {
	m := schemaManifest(t, "type: object\nproperties:\n  a: { type: object, properties: { b: { default: 1 } } }\n  c: { default: x }\n")
	in := map[string]any{"a": map[string]any{}}
	got, err := m.ResolveConfig(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(in) != 1 || len(in["a"].(map[string]any)) != 0 {
		t.Errorf("input mutated: %#v", in)
	}
	got["a"].(map[string]any)["b"] = "changed"
	if len(in["a"].(map[string]any)) != 0 {
		t.Error("result shares memory with input")
	}
}

func TestResolveConfigDefaultIsCopied(t *testing.T) {
	m := schemaManifest(t, "type: object\nproperties:\n  l: { type: array, default: [1] }\n")
	a, _ := m.ResolveConfig(nil)
	a["l"].([]any)[0] = "changed"
	b, _ := m.ResolveConfig(nil)
	if b["l"].([]any)[0] != float64(1) {
		t.Errorf("schema default was mutated: %v", b["l"])
	}
}

func TestResolveConfigNoSchemaPassesThrough(t *testing.T) {
	m := valid()
	got, err := m.ResolveConfig(map[string]any{"a": 1, "b": map[string]any{"c": "d"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": 1, "b": map[string]any{"c": "d"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v want %#v", got, want)
	}
	if got, err := m.ResolveConfig(nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nil input: %#v, %v", got, err)
	}
}

func TestResolveConfigValidationErrors(t *testing.T) {
	const schema = `
type: object
properties:
  root: { type: string }
  port: { type: integer, minimum: 1 }
  db:
    type: object
    properties:
      host: { type: string }
required: [root]
`
	m := schemaManifest(t, schema)
	tests := []struct {
		name string
		in   map[string]any
		want []string
	}{
		{"missing required", map[string]any{}, []string{"/root: missing"}},
		{"wrong type", map[string]any{"root": 5}, []string{"/root: "}},
		{"nested path", map[string]any{"root": "r", "db": map[string]any{"host": 1}}, []string{"/db/host: "}},
		{"multiple", map[string]any{"port": 0, "db": 3}, []string{"/root: missing", "/port: ", "/db: "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := m.ResolveConfig(tt.in)
			if err == nil {
				t.Fatal("want error")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q missing %q", err, w)
				}
			}
			if n := len(strings.Split(err.Error(), "\n")); n != len(tt.want) {
				t.Errorf("want %d lines, got %d:\n%v", len(tt.want), n, err)
			}
		})
	}
}

func TestResolveConfigRootErrorHasPointer(t *testing.T) {
	m := schemaManifest(t, "type: object\n")
	m.ConfigSchema["maxProperties"] = 0
	_, err := m.ResolveConfig(map[string]any{"a": 1})
	if err == nil || !strings.HasPrefix(err.Error(), "/: ") {
		t.Errorf("error = %v, want prefix \"/: \"", err)
	}
}

func TestResolveConfigInvalidSchema(t *testing.T) {
	m := valid()
	m.ConfigSchema = map[string]any{"type": "bogus"}
	if _, err := m.ResolveConfig(nil); err == nil {
		t.Error("want error for uncompilable schema")
	}
}

func TestResolveConfigQuotedPropertyName(t *testing.T) {
	m := mustParse(t, "apiVersion: kigumi/v1\nname: p\nversion: \"1\"\nconfigSchema:\n  type: object\n  required: [\"it's/a~b\"]\n")
	_, err := m.ResolveConfig(nil)
	if want := "/it's~1a~0b: missing"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestIsPublic(t *testing.T) {
	m := &Manifest{Public: []string{"/assets/", "/logo.svg"}}
	for rel, want := range map[string]bool{
		"/assets/": true, "/assets/x/y.js": true, "/assets": false, "/assetsx/": false,
		"/logo.svg": true, "/logo.svg/x": false, "/": false, "": false,
	} {
		if got := m.IsPublic(rel); got != want {
			t.Errorf("IsPublic(%q) = %v, want %v", rel, got, want)
		}
	}
}

func TestEventData(t *testing.T) {
	m := valid()
	m.Events = &Events{Publishes: []EventType{
		{Type: "ok.a.v1", Description: "x", Schema: map[string]any{"type": "object", "required": []any{"n"}, "properties": map[string]any{"n": map[string]any{"type": "integer"}}}},
		{Type: "ok.b.v1", Description: "x"},
	}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	a, _ := m.Events.Publish("ok.a.v1")
	b, _ := m.Events.Publish("ok.b.v1")
	if a.Visibility != VisibilityPlugins || a.Browser() {
		t.Errorf("default visibility %q", a.Visibility)
	}
	for _, c := range []struct {
		t    *EventType
		data string
		ok   bool
	}{
		{a, `{"n":1}`, true}, {a, `{"n":"x"}`, false}, {a, `{}`, false}, {a, ``, false}, {a, `nope`, false},
		{b, ``, true}, {b, `{}`, false},
	} {
		if err := c.t.ValidateData([]byte(c.data)); (err == nil) != c.ok {
			t.Errorf("%s %q: %v", c.t.Type, c.data, err)
		}
	}
	if _, ok := m.Events.Publish("ok.c.v1"); ok {
		t.Error("an undeclared type")
	}
	for _, c := range []struct {
		pattern string
		ok      bool
	}{{"catalog.entity.changed.v1", true}, {"catalog.*", true}, {"catalog.entity.*", true}, {"catalogue.x.v1", false}, {"ok.a.v1", false}} {
		e := &Events{Subscribes: []string{"catalog.*"}}
		if e.MaySubscribe(c.pattern) != c.ok {
			t.Errorf("catalog.* covers %s: want %v", c.pattern, c.ok)
		}
	}
	var none *Events
	if none.MaySubscribe("a.b.v1") {
		t.Error("no events subscribes to nothing")
	}
}

func metricsPrefix(p string) *Telemetry { return &Telemetry{Metrics: &TelemetryMetrics{Prefix: p}} }

// TestServesMetrics: telemetry.metrics says the plugin serves metrics, and
// the metrics: true it replaced is refused, not read as unknown.
func TestServesMetrics(t *testing.T) {
	for _, c := range []struct {
		m    Manifest
		want bool
		own  string
	}{
		{Manifest{}, false, "billing"},
		{Manifest{Telemetry: &Telemetry{}}, false, "billing"},
		{Manifest{Telemetry: &Telemetry{Metrics: &TelemetryMetrics{}}}, true, "billing"},
		{Manifest{Telemetry: metricsPrefix("invoices")}, true, "invoices"},
	} {
		if got := c.m.ServesMetrics(); got != c.want {
			t.Errorf("%+v: ServesMetrics %v", c.m, got)
		}
		if got := c.m.OwnMetrics("billing"); got != c.own {
			t.Errorf("%+v: OwnMetrics %q, want %q", c.m, got, c.own)
		}
	}
	m, err := Parse([]byte(`{"apiVersion": "kigumi/v1", "name": "b", "version": "1.0.0", "telemetry": {"metrics": {"prefix": "invoices"}}}`))
	if err != nil || !m.ServesMetrics() || m.OwnMetrics("b") != "invoices" {
		t.Errorf("parsed %+v %v", m, err)
	}
	for _, old := range []string{"true", "false"} {
		m, err := Parse([]byte(`{"apiVersion": "kigumi/v1", "name": "b", "version": "1.0.0", "metrics": ` + old + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "metrics: replaced by telemetry.metrics") {
			t.Errorf("metrics: %s: %v", old, err)
		}
	}
}

// A provider says how its bearer tokens start; an empty list, that it takes
// none, is not the same as none said.
func TestBearerPrefixes(t *testing.T) {
	for _, tt := range []struct {
		prefixes *[]string
		ok       bool
	}{
		{nil, true},
		{&[]string{}, true},
		{&[]string{"kgm_", "acme-v1."}, true},
		{&[]string{"k_"}, false},
		{&[]string{""}, false},
		{&[]string{"has space"}, false},
		{&[]string{"aaa", "bbb", "ccc", "ddd", "eee", "fff", "ggg", "hhh", "iii"}, false},
	} {
		m := &Manifest{Name: "a", Version: "1.0.0", Provides: []string{AuthCapability}, Auth: &Auth{Label: "x", BearerPrefixes: tt.prefixes}}
		bad := false
		if err := m.Validate(); err != nil {
			bad = strings.Contains(err.Error(), "bearerPrefixes")
		}
		if bad == tt.ok {
			t.Errorf("%v: refused %v", tt.prefixes, bad)
		}
	}
	raw, err := json.Marshal(Auth{Label: "x", BearerPrefixes: &[]string{}})
	if err != nil || !strings.Contains(string(raw), `"bearerPrefixes":[]`) {
		t.Errorf("an empty list is lost: %s %v", raw, err)
	}
}

func TestWhenDown(t *testing.T) {
	for _, tt := range []struct {
		capability, value, want string
	}{
		{"catalog.v1", "refuse", ""},
		{"catalog.v1", "stale", ""},
		{"notify.v1", "hide", ""},
		{"permission.v1", "refuse", ""},
		{"permission.v1", "hide", "whenDown.permission.v1: must be refuse"},
		{"catalog.v1", "ignore", "whenDown.catalog.v1: must be refuse, stale or hide"},
		{"picker.v1", "hide", "whenDown.picker.v1: not a capability"},
	} {
		m := &Manifest{Name: "a", Version: "1.0.0", Requires: []string{"catalog.v1"}, Optional: []string{"permission.v1", "notify.v1"}, WhenDown: map[string]string{tt.capability: tt.value}}
		got := ""
		if err := m.Validate(); err != nil {
			got = err.Error()
		}
		if tt.want == "" && strings.Contains(got, "whenDown") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %s: %q, want %q", tt.capability, tt.value, got, tt.want)
		}
	}
}
