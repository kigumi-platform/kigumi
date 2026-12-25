# Build a plugin for your portal

You build a page called **My services**. It greets the person who is signed in, lists what their teams own, and lets some of them download the list.

On the way you use the three things most plugins need: who is asking, the catalog, and permissions.

This continues from [Getting started](../getting-started.md): you have a portal in `my-portal`, with alice, bob and a small catalog. New to how plugins work? [Your first plugin](../plugin-development.md#your-first-plugin) explains the basics in ten minutes.

You need Go. The page uses the [Go SDK](https://kigumi.sadman.xyz/kigumi-plugins), which does the routine work. Run every command from `my-portal`.

## 1. Set up the module

```sh
mkdir -p my-services
cd my-services
go mod init example.com/my-services
go mod edit -replace kigumi.sadman.xyz/kigumi-plugins/sdk/go=../../kigumi-plugins/sdk/go
go mod edit -replace kigumi.sadman.xyz/kigumi/spec=../../kigumi/spec
```

The two `replace` lines point Go at the checkouts next to your portal.

## 2. Write the plugin

Save this as `my-services/main.go`:

```go
package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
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

const manifest = `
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
`

var page = template.Must(template.New("page").Parse(`<!doctype html>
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
`))

type service struct{ Name, Lifecycle string }

type server struct {
	people  *identity.Verifier
	catalog *catalog.Client
	authz   *authz.Client
}

func main() {
	core, token := os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN")
	logs.Setup(os.Stderr, os.Getenv)
	s := &server{
		people:  identity.NewVerifier(core, os.Getenv("KIGUMI_PLUGIN_NAME"), nil),
		catalog: &catalog.Client{Core: core, Token: token},
		authz:   &authz.Client{Core: core, Token: token},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		fmt.Fprint(w, manifest)
	})
	mux.HandleFunc("PUT /_kigumi/config", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent) // it has no settings
	})
	mux.HandleFunc("GET /_kigumi/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status": "ok"}`)
	})
	mux.HandleFunc("GET /my-services/{$}", s.handlePage)
	mux.HandleFunc("GET /my-services/list.csv", s.handleDownload)

	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "only core can call this plugin", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})

	addr, err := listener.Address("", os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	ln, cleanup, err := listener.Open(addr)
	if err != nil {
		log.Fatal(err)
	}
	defer cleanup()
	log.Fatal(http.Serve(ln, logs.Middleware(guard)))
}

func (s *server) handlePage(w http.ResponseWriter, r *http.Request) {
	person, err := s.people.Verify(r.Context(), r.Header.Get(identity.Header))
	if err != nil {
		http.Error(w, "Sign in to see your services.", http.StatusUnauthorized)
		return
	}
	services, err := s.services(r)
	if err != nil {
		slog.WarnContext(r.Context(), "cannot read the catalog", "err", err)
		http.Error(w, "Couldn't load your services. Try again.", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page.Execute(w, map[string]any{
		"Name":        cmp.Or(person.Name, person.Sub),
		"Services":    services,
		"CanDownload": s.canDownload(r),
	})
}

func (s *server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if !s.canDownload(r) {
		http.Error(w, "You don't have permission to download the list.", http.StatusForbidden)
		return
	}
	services, err := s.services(r)
	if err != nil {
		http.Error(w, "Couldn't load your services. Try again.", http.StatusBadGateway)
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

Build it, and go back to `my-portal`:

```sh
go mod tidy
go build -o bin/my-services .
cd ..
```

## 3. Add it to your portal

Add it to the end of `kigumi.yml`:

```yaml
  - name: my-services
    run: ./my-services/bin/my-services
```

Restart kigumi. **My services** is in the sidebar. As bob, you see:

```text
Hello, Bob
Shop (production)
```

As alice, you see Billing instead, and a **Download** link.

## 4. Let bob download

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

## How it works

**Who is asking.** Core sends a signed token in `X-Kigumi-Identity` with every request. `Verify` checks it and gives you the person. Never trust a name from anywhere else.

**The catalog.** The page asks `catalog.v1`, not the catalog plugin by name. `my-groups` stands for the groups of the person whose token you pass on, as their `User` entity has them. The catalog applies its own permissions, so your page can't show something they may not read.

**Permissions.** The manifest declares `my-services.list.read`, and `canDownload` asks about it. The page hides the link, and the download checks again. Always do both: anyone can type the URL.

**Failing safely.** When the permission plugin can't answer, `canDownload` is `false`. When the catalog can't, people see what to do next, and the cause is in the log.

## Take it further

| To | Read |
|---|---|
| Add settings an operator can change | [Manifest](manifest.md) |
| Rebuild and restart only this plugin | [Change and restart](running.md#change-and-restart) |
| Update the page when the catalog changes | [Events](events.md) |
| Record who downloaded the list | [Audit events](audit.md) |
| Test it against the contracts | [Testing](testing.md) |
