# Build a plugin for your portal

You build a page called **My services**. It greets the person who is signed in, lists what their teams own, and lets some of them download the list.

On the way you use the three things most plugins need: who is asking, the catalog, and permissions.

This continues from [Getting started](../getting-started.md): you have a portal in `my-portal`, with alice, bob and a small catalog. New to how plugins work? [Your first plugin](../plugin-development.md#your-first-plugin) explains the basics in ten minutes.

You need Go. The plugin uses the [Go SDK](https://kigumi.sadman.xyz/kigumi-plugins), which does the routine work. Run every command from `my-portal`.

## 1. Create it

Stop kigumi with Ctrl-C and let it write a plugin to start from:

```sh
bin/kigumi plugins new my-services
```

`my-services` now has a small working plugin: `main.go`, its page `page.html`, its manifest `plugin.yml` and a test. Add it to the end of `kigumi.yml`:

```yaml
  - name: my-services
    run: ./my-services/bin/my-services
```

Start kigumi again, this time with `dev` instead of `run`:

```sh
bin/kigumi dev
```

It builds your plugin first. Sign in as bob and open **My services** in the sidebar:

```text
Hello, Bob
```

Leave it running. Each time you save one of the plugin's files, kigumi builds the plugin again and your page reloads. If the code doesn't build, the page shows why.

## 2. Show their services

Three files change. Until all of them are saved, the page shows an error.

**The manifest** says what the plugin needs and which permission it has. Save this as `my-services/plugin.yml`:

```yaml
apiVersion: kigumi/v1
name: my-services
version: 0.1.0
description: What my teams own
requires: [catalog.v1]
optional: [permission.v1]
permissions:
  - name: my-services.list.read
    description: Download the list of my services
ui:
  entry: /
  nav:
    label: My services
    icon: box
```

**The page** gets a list and a link. Save this as `my-services/page.html`:

```html
<!doctype html>
<html lang="en">
<head>
<title>My services</title>
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
</head>
<body>
<kigumi-shell>
<h1>Hello, {{.Name}}</h1>
{{if .Services}}<ul>
{{range .Services}}<li>{{.Name}} ({{.Lifecycle}})</li>
{{end}}</ul>
{{else}}<p>Your teams own no services yet.</p>
{{end}}{{if .CanDownload}}<a href="/my-services/list.csv">Download</a>{{end}}
</kigumi-shell>
</body>
</html>
```

**The server** asks the catalog and checks the permission. Save this as `my-services/main.go`:

```go
// Command my-services is a kigumi plugin.
package main

import (
	"cmp"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"log/slog"
	"net/http"
	"os"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/entitymatch"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/listener"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/logs"
)

// manifest tells kigumi what the plugin has and needs.
//
//go:embed plugin.yml
var manifest string

//go:embed page.html
var pageHTML string

var page = template.Must(template.New("page").Parse(pageHTML))

type service struct{ Name, Lifecycle string }

type server struct {
	token string
	// verify checks who a request is for.
	verify  func(*http.Request) (identity.Identity, error)
	catalog *catalog.Client
	authz   *authz.Client
}

func main() {
	logs.Setup(os.Stderr, os.Getenv)
	core, token := os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN")
	people := identity.NewVerifier(core, os.Getenv("KIGUMI_PLUGIN_NAME"), nil)
	s := &server{
		token:   token,
		catalog: &catalog.Client{Core: core, Token: token},
		authz:   &authz.Client{Core: core, Token: token},
		verify: func(r *http.Request) (identity.Identity, error) {
			return people.Verify(r.Context(), r.Header.Get(identity.Header))
		},
	}
	addr, err := listener.Address("", os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	ln, cleanup, err := listener.Open(addr)
	if err != nil {
		log.Fatal(err)
	}
	defer cleanup()
	log.Fatal(http.Serve(ln, logs.Middleware(s.handler())))
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		fmt.Fprint(w, manifest)
	})
	// Core sends the plugin's config from kigumi.yml here. Describe it in
	// plugin.yml (configSchema), then read it from the body.
	mux.HandleFunc("PUT /_kigumi/config", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_kigumi/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status": "ok"}`)
	})
	mux.HandleFunc("GET /my-services/{$}", s.handlePage)
	mux.HandleFunc("GET /my-services/list.csv", s.handleDownload)

	// Only core has the token, so nobody else can call the plugin.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" || r.Header.Get("Authorization") != "Bearer "+s.token {
			http.Error(w, "only core can call this plugin", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *server) handlePage(w http.ResponseWriter, r *http.Request) {
	person, err := s.verify(r)
	switch {
	case errors.Is(err, identity.ErrUnavailable):
		http.Error(w, "Couldn't check who you are. Try again.", http.StatusServiceUnavailable)
		return
	case err != nil:
		http.Error(w, "Sign in to see this page.", http.StatusUnauthorized)
		return
	}
	services, err := s.services(r)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		http.Error(w, "Couldn't load your services. Try again.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	err = page.Execute(w, map[string]any{
		"Name":        cmp.Or(person.Name, person.Sub),
		"Services":    services,
		"CanDownload": s.canDownload(r),
	})
	if err != nil {
		slog.WarnContext(r.Context(), "page not written", "err", err)
	}
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if !s.canDownload(r) {
		http.Error(w, "You don't have permission to download the list.", http.StatusForbidden)
		return
	}
	services, err := s.services(r)
	if err != nil {
		http.Error(w, "Couldn't load your services. Try again.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	out := csv.NewWriter(w)
	for _, svc := range services {
		out.Write([]string{svc.Name, svc.Lifecycle})
	}
	out.Flush()
}

// services asks the catalog, as the person, what their groups own.
func (s *server) services(r *http.Request) ([]service, error) {
	found, err := s.catalog.QueryEntities(r.Context(), r.Header.Get(identity.Header), catalog.Select{
		Selector: entitymatch.Match{Kinds: []string{"component"}, Owners: []string{"my-groups"}},
		Limit:    50,
	})
	if err != nil {
		return nil, err
	}
	var out []service
	for _, item := range found.Items {
		var e struct {
			Metadata struct{ Name, Title string }
			Spec     struct{ Lifecycle string }
		}
		if err := json.Unmarshal(item, &e); err != nil {
			return nil, err
		}
		out = append(out, service{cmp.Or(e.Metadata.Title, e.Metadata.Name), e.Spec.Lifecycle})
	}
	return out, nil
}

// canDownload reports whether the person holds the plugin's permission. No
// answer counts as no.
func (s *server) canDownload(r *http.Request) bool {
	ok, err := s.authz.Allowed(r.Context(), r.Header.Get(identity.Header), authz.Check{Permission: "my-services.list.read"})
	return err == nil && ok
}
```

The new imports need more of the SDK. Go fetches it:

```sh
go -C my-services mod tidy
```

Look at the page again. As bob, you see:

```text
Hello, Bob
Shop (production)
```

As alice, you see Billing instead, and a **Download** link.

## 3. Let bob download

Alice can download because her role allows everything. Bob needs the permission your plugin declared. Save this as `policies/my-services.yaml`:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata:
  name: my-services-reader
spec:
  permissions: [my-services.list.read]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata:
  name: dev-download-services
spec:
  role: my-services-reader
  subjects: [group:default/dev]
```

Wait a few seconds and reload the page as bob. The **Download** link is there. You changed no code, and restarted nothing.

## 4. Test it

The starter came with a test. Yours needs a catalog, so the new one plays core. Save this as `my-services/main_test.go`:

```go
package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/authz"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/catalog"
	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/identity"
)

// get opens path as core does, for Alice, whose teams own Billing.
func get(t *testing.T, path, token string) *httptest.ResponseRecorder {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "/catalog.v1/") {
			http.NotFound(w, r) // no permission plugin
			return
		}
		w.Write([]byte(`{"items": [{"metadata": {"name": "billing"}, "spec": {"lifecycle": "production"}}]}`))
	}))
	defer core.Close()
	s := &server{
		token:   "secret",
		catalog: &catalog.Client{Core: core.URL, Token: "secret"},
		authz:   &authz.Client{Core: core.URL, Token: "secret"},
		verify: func(*http.Request) (identity.Identity, error) {
			return identity.Identity{Name: "Alice"}, nil
		},
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(identity.Header, "alice")
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	return w
}

func TestPage(t *testing.T) {
	w := get(t, "/my-services/", "secret")
	if body := w.Body.String(); w.Code != 200 || !strings.Contains(body, "billing (production)") || strings.Contains(body, "Download") {
		t.Errorf("the page answered %d: %s", w.Code, body)
	}
}

func TestDownloadNeedsPermission(t *testing.T) {
	if w := get(t, "/my-services/list.csv", "secret"); w.Code != 403 {
		t.Errorf("the download answered %d, want 403", w.Code)
	}
}

func TestOnlyCoreCalls(t *testing.T) {
	if w := get(t, "/my-services/", "wrong"); w.Code != 401 {
		t.Errorf("a wrong token got %d, want 401", w.Code)
	}
}
```

Run it:

```sh
make -C my-services test
```

## How it works

**Who is asking.** Core sends a signed token in `X-Kigumi-Identity` with every request. `Verify` checks it and gives you the person. Never trust a name from anywhere else.

**The catalog.** The page asks `catalog.v1`, not the catalog plugin by name. `my-groups` stands for the groups of the person whose token you pass on, as their `User` entity has them. The catalog applies its own permissions, so your page can't show something they may not read.

**Permissions.** The manifest declares `my-services.list.read`, and `canDownload` asks about it. The page hides the link, and the download checks again. Always do both: anyone can type the URL.

**Failing safely.** When the permission plugin can't answer, `canDownload` is `false`. When the catalog can't, people see what to do next, and the cause is in the log.

## Take it further

| To | Read |
|---|---|
| Add settings an operator can change | [Manifest](manifest.md) |
| Build it another way, or restart it by hand | [Change and restart](running.md#change-and-restart) |
| Update the page when the catalog changes | [Events](events.md) |
| Record who downloaded the list | [Audit events](audit.md) |
| Test it against the contracts | [Testing](testing.md) |
