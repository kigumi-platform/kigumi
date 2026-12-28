# Writing a plugin

A plugin is an HTTP server. Core starts it, sends it requests and tells it who is asking. You can write one in any language.

This page builds a small plugin in about ten minutes. After that, pick the guide for what you want to do next.

## Your first plugin

You need Go 1.27 or newer, `make` and `curl`. Run every command from the root of this repository.

### 1. Build kigumi

```sh
make build
```

### 2. Write the plugin

Save this as `hello/main.go`. It shows a page with a greeting that you set in kigumi's config.

```go
package main

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
)

const manifest = `
apiVersion: kigumi/v1
name: hello
version: 0.1.0
description: Says hello
ui:
  entry: /
  nav:
    label: Hello
    icon: smile
configSchema:
  type: object
  properties:
    greeting: { type: string, default: Hello }
`

func main() {
	var greeting atomic.Pointer[string] // nil until core sends the config

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_kigumi/manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		fmt.Fprint(w, manifest)
	})
	mux.HandleFunc("PUT /_kigumi/config", func(w http.ResponseWriter, r *http.Request) {
		var config struct{ Greeting string }
		if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
			fail(w, http.StatusBadRequest, "invalid_config", "the config is not valid JSON")
			return
		}
		greeting.Store(&config.Greeting)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_kigumi/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if greeting.Load() == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"status": "waiting for config"}`)
			return
		}
		fmt.Fprint(w, `{"status": "ok"}`)
	})
	mux.HandleFunc("GET /hello/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<h1>%s from a plugin</h1>\n", html.EscapeString(*greeting.Load()))
	})

	// Only core has this token, so nobody else can call the plugin.
	want := "Bearer " + os.Getenv("KIGUMI_TOKEN")
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			fail(w, http.StatusUnauthorized, "unauthenticated", "only core can call this plugin")
			return
		}
		mux.ServeHTTP(w, r)
	})

	// Core chooses the address: a Unix socket of the plugin's own.
	socket := strings.TrimPrefix(os.Getenv("KIGUMI_LISTEN"), "unix:")
	os.Remove(socket) // left over from a restart
	listener, err := net.Listen("unix", socket)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(listener, guard))
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
```

Build it:

```sh
go build -o bin/hello ./hello
```

### 3. Let someone in

Core is not ready without a sign-in plugin. A real setup uses one from [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins). Here, the test plugin `echo` lets everyone in as a guest:

```sh
go build -o bin/echo ./internal/testplugin/echo
cat > bin/guest <<'END'
#!/bin/sh
export ECHO_AUTH_GUEST=1
export ECHO_MANIFEST='apiVersion: kigumi/v1
name: guest
version: 0.0.0
provides: [auth.v1]
auth:
  label: Continue as guest
  anonymous: true
'
exec "$(dirname "$0")/echo"
END
chmod +x bin/guest
```

### 4. Run it

Save this as `kigumi.yml`:

```yaml
apiVersion: kigumi/v1
server:
  listen: 127.0.0.1:8080
plugins:
  - name: guest
    run: ./bin/guest
    trustRoot: true
  - name: hello
    run: ./bin/hello
    config:
      greeting: Good morning
```

`trustRoot: true` confirms that you trust this plugin to say who people are. Core asks for it on every sign-in, permission and catalog plugin.

Start kigumi:

```sh
./bin/kigumi run
```

In another terminal, ask for the page:

```console
$ curl -s http://127.0.0.1:8080/hello/
<h1>Good morning from a plugin</h1>
```

`./bin/kigumi plugins list` shows both plugins and whether they are ready.

### What happened

1. Core started `bin/hello` and gave it a socket, a token and a data directory in its [environment](plugins/running.md#environment).
2. It read the [manifest](plugins/manifest.md), checked the config against `configSchema` and sent it with `PUT /_kigumi/config`.
3. The plugin answered its health check with `200`, so core began sending it traffic.
4. Your request went to core, which checked who you are and passed it on.

### 5. Change it

Stop kigumi with Ctrl-C and start it with `dev` instead of `run`:

```sh
./bin/kigumi dev
```

Now change the text in `hello/main.go` and save it. kigumi builds the plugin and restarts it, and the page has the new text a moment later. [Change and restart](plugins/running.md#change-and-restart) has the details.

**Next:** [build a plugin for your portal](plugins/tutorial.md). It starts from `kigumi plugins new`, and adds who is asking, the catalog and permissions.

## Guides

| I want to | Read |
|---|---|
| Declare what my plugin has and needs | [Manifest](plugins/manifest.md) |
| Run it, change it, write logs, deploy it apart from core | [Running a plugin](plugins/running.md) |
| Report health, and survive failures | [Health](plugins/health.md) |
| Handle requests, see who is asking, answer errors | [Requests](plugins/requests.md) |
| Use another plugin, such as the catalog | [Calling capabilities](plugins/capabilities.md) |
| Connect a tool, such as a git host, registry or deploy tool | [Providing capabilities](plugins/providing.md) |
| Decide who can do what | [Permissions](plugins/permissions.md) |
| Sign people in | [Sign-in plugins](plugins/sign-in.md) |
| React to changes, or tell others about mine | [Events](plugins/events.md) |
| Record who did what | [Recording audit events](plugins/audit.md) |
| Show a count beside a menu item or tab | [Badges](plugins/badges.md) |
| Serve metrics and traces | [Metrics and traces](plugins/telemetry.md) |
| Test it against the contracts | [Testing](plugins/testing.md) |

Writing in Go? The [Go SDK](https://kigumi.sadman.xyz/kigumi-plugins) does much of this for you. It is optional: it only wraps the HTTP protocol.

## Reference

- **The plugin protocol:** [spec/plugin/openapi.yml](../spec/plugin/openapi.yml), every endpoint and manifest field.
- **Core's own API:** [spec/core/openapi.yml](../spec/core/openapi.yml).
- **The capabilities:** one contract each, listed in [Contracts](plugins/contracts.md).

## Examples

- **The first-party plugins** in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) are complete, real plugins.
- **The [echo plugin](../internal/testplugin/echo/main.go)** answers every request with a description of it. Use it to see exactly what core sends. Its behaviour is set through `ECHO_*` variables, which its `run` function reads. The [end-to-end test](../e2e/e2e_test.go) uses them.
