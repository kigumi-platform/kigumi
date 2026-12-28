package e2e

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// docBlock is the first code block of lang in doc that contains text.
func docBlock(t *testing.T, doc, lang, text string) string {
	t.Helper()
	for _, m := range regexp.MustCompile("(?ms)^```"+lang+"\n(.*?)^```").FindAllStringSubmatch(doc, -1) {
		if strings.Contains(m[1], text) {
			return m[1]
		}
	}
	t.Fatalf("no %s block with %q", lang, text)
	return ""
}

// TestPortalGuides follows docs/getting-started.md and then
// docs/plugins/tutorial.md, with the files and commands they give, and
// checks that alice and bob see what the pages say. It needs kigumi-plugins:
// next to this repository, or where KIGUMI_PLUGINS says.
func TestPortalGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	plugins := os.Getenv("KIGUMI_PLUGINS")
	if plugins == "" {
		plugins = "../../kigumi-plugins"
	}
	plugins, err := filepath.Abs(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plugins, "sdk", "go", "go.mod")); err != nil {
		t.Skipf("no kigumi-plugins at %s; set KIGUMI_PLUGINS", plugins)
	}
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	guide, tutorial := read("../docs/getting-started.md"), read("../docs/plugins/tutorial.md")

	// The pages install the released versions. The test takes the same modules
	// and files from this checkout and the plugins' instead.
	root, err := os.MkdirTemp("", "kgpor") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	portal := filepath.Join(root, "my-portal")
	core, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(portal, 0o755); err != nil {
		t.Fatal(err)
	}
	// local replaces every match of re in script, and fails without one.
	local := func(script, re, with string) string {
		t.Helper()
		r := regexp.MustCompile(re)
		if !r.MatchString(script) {
			t.Fatalf("no %s in\n%s", re, script)
		}
		return r.ReplaceAllString(script, with)
	}
	sh := func(dir, script, stdin string) {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
		cmd.Env = append(os.Environ(), "GOWORK=off", "PWD="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s\n%v\n%s", script, err, out)
		}
	}
	install := docBlock(t, guide, "sh", "go install")
	install = local(install, `go install kigumi\.sadman\.xyz/kigumi/cmd/kigumi@latest`, "go -C '"+core+"' install ./cmd/kigumi")
	install = local(install, `go install kigumi\.sadman\.xyz/kigumi-plugins/([a-z-]+)@latest`, "go -C '"+plugins+"/$1' install .")
	sh(portal, install, "")

	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(portal, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const listen = "127.0.0.1:8080"
	addr := freeAddr(t)
	config := docBlock(t, guide, "yaml", "server:")
	if !strings.Contains(config, listen) {
		t.Fatalf("the guide's config does not listen on %s", listen)
	}
	config = strings.Replace(config, listen, addr, 1)

	write("kigumi.yml", config) // the commands that add people read it
	const password = "correct horse"
	users := docBlock(t, guide, "sh", "users add")
	for _, line := range strings.Split(strings.TrimSpace(users), "\n") {
		sh(portal, line, password+"\n"+password+"\n")
	}

	var logs strings.Builder
	var running *exec.Cmd
	stop := func() {
		if running != nil {
			running.Process.Signal(syscall.SIGTERM)
			running.Wait()
			running = nil
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			for line := range strings.Lines(logs.String()) {
				if !strings.Contains(line, `"msg":"access"`) {
					t.Log(strings.TrimSpace(line))
				}
			}
		}
	})
	start := func(command string) {
		t.Helper()
		stop()
		write("kigumi.yml", config)
		running = exec.Command("sh", "-c", "exec "+strings.TrimSpace(command))
		running.Dir, running.Stderr = portal, &logs
		running.Env = append(os.Environ(), "PWD="+portal, "GOWORK=off")
		if err := running.Start(); err != nil {
			t.Fatal(err)
		}
	}
	restart := func() { t.Helper(); start(docBlock(t, guide, "sh", "kigumi run")) }
	get := func(user, path string) (int, string) {
		req, err := http.NewRequest("GET", "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth(user, password)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	const wait = 30 * time.Second

	// 1. People sign in.
	restart()
	eventually(t, wait, "alice to be signed in, with a home page", func() bool {
		_, me := get("alice", "/_kigumi/me")
		code, _ := get("alice", "/home/")
		return strings.Contains(me, "user:default/alice") && code == 200
	})

	// 2. A catalog, which everyone reads.
	entities := docBlock(t, guide, "yaml", "kind: Component")
	write("catalog/acme.yaml", entities)
	config = strings.Replace(config, "plugins:\n", docBlock(t, guide, "yaml", "users: catalog")+"plugins:\n", 1) +
		docBlock(t, guide, "yaml", "name: catalog-source-fs")
	restart()
	const shop, billing = "/api/_cap/catalog.v1/entities/component/default/shop", "/api/_cap/catalog.v1/entities/component/default/billing"
	eventually(t, wait, "bob to read billing while permissions are off", func() bool {
		code, body := get("bob", billing)
		return code == 200 && strings.Contains(body, "Sends the invoices.")
	})
	write("catalog/acme.yaml", strings.Replace(entities, "Where customers buy things.", "Changed.", 1))
	eventually(t, wait, "a changed file to show without a restart", func() bool {
		_, body := get("bob", shop)
		return strings.Contains(body, "Changed.")
	})

	// 3. Policies: bob reads what dev owns, and only finds the rest.
	sh(portal, local(docBlock(t, guide, "sh", "examples/policies"), `https://raw\.githubusercontent\.com/kigumi-platform/kigumi-plugins/main/`, "file://"+plugins+"/"), "")
	config += docBlock(t, guide, "yaml", "name: permission-rbac")
	restart()
	eventually(t, wait, "bob to read shop and only find billing, and alice to read both", func() bool {
		own, _ := get("bob", shop)
		_, list := get("bob", "/catalog/")
		_, other := get("bob", billing)
		all, body := get("alice", billing)
		return own == 200 && strings.Contains(list, "Billing") && strings.Contains(list, "Limited") &&
			!strings.Contains(other, "Sends the invoices.") && all == 200 && strings.Contains(body, "Sends the invoices.")
	})
	if code, _ := get("alice", "/permissions/"); code != 200 {
		t.Errorf("alice's Permissions page: %d", code)
	}

	// The plugin tutorial, in the same portal, with kigumi dev running from
	// its first page to its end.
	stop()
	create := exec.Command("sh", "-c", strings.TrimSpace(docBlock(t, tutorial, "sh", "plugins new")))
	create.Dir = portal
	create.Env = append(os.Environ(), "PWD="+portal, "GOPROXY=off", "GOWORK=off") // it gets the SDK of this checkout below
	if out, _ := create.CombinedOutput(); !strings.Contains(string(out), "Created my-services.") {
		t.Fatalf("kigumi plugins new: %s", out)
	}
	sh(portal, "go -C my-services mod edit -replace 'kigumi.sadman.xyz/kigumi-plugins/sdk/go="+plugins+"/sdk/go' -replace 'kigumi.sadman.xyz/kigumi/spec="+core+"/spec'", "")
	sh(portal, "go -C my-services mod tidy", "")
	sh(portal, "make -C my-services test", "")
	config += docBlock(t, tutorial, "yaml", "name: my-services")
	start(docBlock(t, tutorial, "sh", "kigumi dev"))
	const page, list = "/my-services/", "/my-services/list.csv"
	shows := func(what, block string, not ...string) {
		t.Helper()
		seen := strings.Split(strings.TrimSpace(docBlock(t, tutorial, "text", block)), "\n")
		eventually(t, wait, what, func() bool {
			_, body := get("bob", page)
			for _, line := range seen {
				if !strings.Contains(body, line) {
					return false
				}
			}
			for _, x := range not {
				if strings.Contains(body, x) {
					return false
				}
			}
			return true
		})
	}
	shows("the starter's page", "Hello, Bob")
	devState := func() string {
		_, body := get("bob", "/_kigumi/dev")
		return body
	}
	write("my-services/plugin.yml", docBlock(t, tutorial, "yaml", "my-services.list.read"))
	write("my-services/page.html", docBlock(t, tutorial, "html", "CanDownload"))
	server := docBlock(t, tutorial, "go", "package main")
	write("my-services/main.go", server)
	eventually(t, wait, "the SDK's missing parts to be told", func() bool { return strings.Contains(devState(), "missing go.sum entry") })
	write("my-services/main_test.go", docBlock(t, tutorial, "go", "TestDownloadNeedsPermission"))
	sh(portal, docBlock(t, tutorial, "sh", "mod tidy"), "")
	shows("the page the tutorial shows bob", "Shop", "Billing", "Download")
	write("my-services/main.go", strings.Replace(server, "func main() {", "func main() { nope", 1))
	eventually(t, wait, "a build that fails to be told", func() bool {
		return strings.Contains(devState(), `"build-failed"`) && strings.Contains(devState(), "undefined: nope")
	})
	shows("the page as before while the plugin doesn't build", "Shop")
	write("my-services/main.go", server)
	eventually(t, wait, "a build that works to clear it", func() bool { return strings.Contains(devState(), `"plugins":[]`) })
	sh(portal, docBlock(t, tutorial, "sh", "my-services test"), "")
	if code, _ := get("bob", list); code != http.StatusForbidden {
		t.Errorf("bob downloads before he may: %d", code)
	}
	if _, body := get("alice", page); !strings.Contains(body, "Billing (production)") || strings.Contains(body, "Shop") || !strings.Contains(body, "Download") {
		t.Errorf("alice's page: %s", body)
	}
	write("policies/my-services.yaml", docBlock(t, tutorial, "yaml", "my-services-reader"))
	eventually(t, wait, "bob to download once a policy lets him", func() bool {
		code, body := get("bob", list)
		_, html := get("bob", page)
		return code == 200 && body == "Shop,production\n" && strings.Contains(html, "Download")
	})
}
