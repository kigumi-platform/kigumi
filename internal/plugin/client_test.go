package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/testplugin"
)

// startEcho runs the echo binary on a unix socket and returns the socket path.
func startEcho(t *testing.T, name, token string, env ...string) string {
	t.Helper()
	bin := testplugin.Build(t)
	dir, err := os.MkdirTemp("", "kg")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "p.sock")
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(),
		"KIGUMI_PLUGIN_NAME="+name,
		"KIGUMI_LISTEN=unix:"+sock,
		"KIGUMI_TOKEN="+token,
	)
	cmd.Env = append(cmd.Env, env...)
	if err := cmd.Start(); err != nil {
		cancel()
		os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		cmd.Wait()
		os.RemoveAll(dir)
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.Dial("unix", sock)
		if err == nil {
			conn.Close()
			return sock
		}
		if time.Now().After(deadline) {
			t.Fatalf("echo did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestUnixClientIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	sock := startEcho(t, "demo", "s3cret")
	c := NewUnixClient("demo", sock, "s3cret")
	if tr, ok := c.Transport().(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatal("unix transport must not use a proxy")
	}
	if _, err := c.Manifest(context.Background()); err != nil {
		t.Fatalf("Manifest with unreachable proxy: %v", err)
	}
}

func TestUnixClientAgainstEcho(t *testing.T) {
	sock := startEcho(t, "demo", "s3cret")
	c := NewUnixClient("demo", sock, "s3cret")
	ctx := context.Background()

	if c.Name() != "demo" {
		t.Errorf("Name = %q", c.Name())
	}
	if c.Target().Host != "plugin.local" {
		t.Errorf("Target = %v", c.Target())
	}

	m, err := c.Manifest(ctx)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.Name != "demo" || m.Version != "0.0.0" {
		t.Errorf("manifest = %+v", m)
	}

	if err := c.Health(ctx); err == nil {
		t.Error("Health before config: want error")
	}
	if err := c.PushConfig(ctx, map[string]any{"k": "v"}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}
	if err := c.Health(ctx); err != nil {
		t.Errorf("Health after config: %v", err)
	}

	// Config is echoed back through the proxy transport.
	req, _ := http.NewRequest("GET", c.Target().String()+"/some/path?x=1", nil)
	resp, err := (&http.Client{Transport: c.Transport()}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Plugin string
		Method string
		Path   string
		Config map[string]any
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Plugin != "demo" || got.Method != "GET" || got.Path != "/some/path" || got.Config["k"] != "v" {
		t.Errorf("echo = %+v", got)
	}
}

func TestUnixClientBadToken(t *testing.T) {
	sock := startEcho(t, "demo", "s3cret")
	c := NewUnixClient("demo", sock, "wrong")
	ctx := context.Background()
	for name, err := range map[string]error{
		"manifest": func() error { _, e := c.Manifest(ctx); return e }(),
		"health":   c.Health(ctx),
		"config":   c.PushConfig(ctx, map[string]any{}),
	} {
		if err == nil || !strings.Contains(err.Error(), "401") {
			t.Errorf("%s: err = %v, want 401", name, err)
		}
	}
}

func TestURLClient(t *testing.T) {
	var gotAuth, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		switch {
		case r.URL.Path == "/_kigumi/manifest":
			w.Write([]byte("apiVersion: kigumi/v1\nname: ext\nversion: 1.0.0\n"))
		case r.URL.Path == "/_kigumi/config":
			b := new(strings.Builder)
			buf := make([]byte, 256)
			n, _ := r.Body.Read(buf)
			b.Write(buf[:n])
			gotBody = b.String()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/_kigumi/health":
			http.Error(w, strings.Repeat("Z", 2000), http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	c, err := NewURLClient("ext", srv.URL+"/", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if c.Target().String() != srv.URL {
		t.Errorf("Target = %v, want %v", c.Target(), srv.URL)
	}
	ctx := context.Background()

	m, err := c.Manifest(ctx)
	if err != nil || m.Name != "ext" {
		t.Fatalf("Manifest = %+v, %v", m, err)
	}
	if gotAuth != "Bearer tok" || gotPath != "/_kigumi/manifest" {
		t.Errorf("auth=%q path=%q", gotAuth, gotPath)
	}

	if err := c.PushConfig(ctx, map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"a":1}` {
		t.Errorf("body = %q", gotBody)
	}

	err = c.Health(ctx)
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("Health err = %v", err)
	}
	if n := strings.Count(err.Error(), "Z"); n != 512 {
		t.Errorf("body bytes in error = %d, want 512", n)
	}
}

func TestURLClientNoTokenOmitsHeader(t *testing.T) {
	var has bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, has = r.Header["Authorization"]
	}))
	defer srv.Close()
	c, _ := NewURLClient("ext", srv.URL, "")
	if err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if has {
		t.Error("Authorization header sent with empty token")
	}
}

func TestURLClientInvalid(t *testing.T) {
	for _, u := range []string{"", "not a url", "ftp://x", "http://"} {
		if _, err := NewURLClient("x", u, ""); err == nil {
			t.Errorf("NewURLClient(%q): want error", u)
		}
	}
}

func TestManifestInvalid(t *testing.T) {
	for name, body := range map[string]string{
		"unparseable": ": : :\n\t-",
		"invalid":     "apiVersion: kigumi/v1\nname: Bad_Name\nversion: 1\n",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(body))
		}))
		c, _ := NewURLClient("x", srv.URL, "")
		var bad *BadManifestError
		if _, err := c.Manifest(context.Background()); !errors.As(err, &bad) {
			t.Errorf("%s: error %v, want a *BadManifestError", name, err)
		}
		srv.Close()
	}
	// Not reaching the plugin is no bad manifest: it is worth asking again.
	c, _ := NewURLClient("x", "http://127.0.0.1:1", "")
	var bad *BadManifestError
	if _, err := c.Manifest(context.Background()); err == nil || errors.As(err, &bad) {
		t.Errorf("unreachable: %v", err)
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, _ := NewURLClient("x", srv.URL, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.Health(ctx); err == nil {
		t.Fatal("want error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("context deadline not honored")
	}
}

func TestPostJSON(t *testing.T) {
	var gotAuth, gotCT, gotBody, gotMethod string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotAuth, gotCT, gotBody, gotMethod = r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(b), r.Method
		w.WriteHeader(status)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c, _ := NewURLClient("x", srv.URL, "tok")

	var out struct{ OK bool }
	if err := c.PostJSON(context.Background(), "/p", map[string]int{"a": 1}, &out); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotAuth != "Bearer tok" || gotCT != "application/json" || gotBody != `{"a":1}` || !out.OK {
		t.Errorf("%q %q %q %q %+v", gotMethod, gotAuth, gotCT, gotBody, out)
	}

	status = 500
	err := c.PostJSON(context.Background(), "/p", struct{}{}, &out)
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("non-2xx: %v", err)
	}

	status = 200
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "not json") }))
	defer bad.Close()
	c2, _ := NewURLClient("y", bad.URL, "")
	if err := c2.PostJSON(context.Background(), "/p", struct{}{}, &out); err == nil {
		t.Error("bad json: want error")
	}
	if err := c.PostJSON(context.Background(), "/p", make(chan int), &out); err == nil {
		t.Error("unencodable: want error")
	}
}

func TestPostJSONRequiresStatus200(t *testing.T) {
	for _, code := range []int{201, 202, 204, 299} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				io.WriteString(w, `{"identity":null}`)
			}))
			defer srv.Close()
			c, _ := NewURLClient("x", srv.URL, "")
			var out map[string]any
			err := c.PostJSON(context.Background(), "/p", struct{}{}, &out)
			if err == nil || !strings.Contains(err.Error(), "status "+strconv.Itoa(code)) {
				t.Errorf("got %v, want status error", err)
			}
		})
	}
}

func TestResponseBodyIsBounded(t *testing.T) {
	tests := []struct {
		name string
		size int
		ok   bool
	}{
		{"at the limit", maxBody, true},
		{"over the limit", maxBody + 1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `"`+strings.Repeat("a", tc.size-2)+`"`)
			}))
			defer srv.Close()
			c, _ := NewURLClient("x", srv.URL, "")
			var out string
			err := c.GetJSON(context.Background(), "/p", &out)
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestEchoAuthV1(t *testing.T) {
	sock := startEcho(t, "auth", "s3cret", "ECHO_AUTH_SUB=alice", "ECHO_AUTH_GROUPS=dev,ops")
	c := NewUnixClient("auth", sock, "s3cret")
	ctx := context.Background()
	last := func() any {
		req, _ := http.NewRequest("GET", c.Target().String()+"/x", nil)
		resp, err := (&http.Client{Transport: c.Transport()}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		v, ok := got["lastAuthRequest"]
		if !ok {
			t.Fatal("lastAuthRequest key missing")
		}
		return v
	}
	if v := last(); v != nil {
		t.Errorf("before any call: %v", v)
	}
	in := map[string]any{"method": "GET", "path": "/a"}
	var out struct {
		Identity struct {
			Sub    string
			Groups []string
		}
	}
	if err := c.PostJSON(ctx, "/_kigumi/cap/auth.v1/authenticate", in, &out); err != nil {
		t.Fatal(err)
	}
	if out.Identity.Sub != "alice" || strings.Join(out.Identity.Groups, ",") != "dev,ops" {
		t.Errorf("out = %+v", out)
	}
	if m, _ := last().(map[string]any); m["path"] != "/a" {
		t.Errorf("lastAuthRequest = %v", last())
	}
	bad := NewUnixClient("auth", sock, "wrong")
	if err := bad.PostJSON(ctx, "/_kigumi/cap/auth.v1/authenticate", in, &out); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("bad token: %v", err)
	}
}

func TestEchoAuthV1NoGroups(t *testing.T) {
	sock := startEcho(t, "auth", "", "ECHO_AUTH_SUB=bob")
	c := NewUnixClient("auth", sock, "")
	var out map[string]map[string]any
	if err := c.PostJSON(context.Background(), "/_kigumi/cap/auth.v1/authenticate", map[string]any{}, &out); err != nil {
		t.Fatal(err)
	}
	if _, has := out["identity"]["groups"]; has || out["identity"]["sub"] != "bob" {
		t.Errorf("out = %v", out)
	}
}

func TestGetJSON(t *testing.T) {
	var gotAuth, gotMethod string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotMethod = r.Header.Get("Authorization"), r.Method
		w.WriteHeader(status)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c, _ := NewURLClient("x", srv.URL, "tok")

	var out struct{ OK bool }
	if err := c.GetJSON(context.Background(), "/p", &out); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "GET" || gotAuth != "Bearer tok" || !out.OK {
		t.Errorf("%q %q %+v", gotMethod, gotAuth, out)
	}

	for _, code := range []int{404, 500} {
		status = code
		err := c.GetJSON(context.Background(), "/p", &out)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != code || !strings.Contains(err.Error(), "status ") {
			t.Errorf("status %d: %v", code, err)
		}
	}

	status = 200
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "not json") }))
	defer bad.Close()
	c2, _ := NewURLClient("y", bad.URL, "")
	err := c2.GetJSON(context.Background(), "/p", &out)
	var se *StatusError
	if err == nil || errors.As(err, &se) {
		t.Errorf("bad json: %v", err)
	}
}

func TestEchoCatalogUsers(t *testing.T) {
	sock := startEcho(t, "cat", "s3cret", `ECHO_CATALOG_USERS={"default/alice":{"kind":"User","metadata":{"name":"alice"}}}`)
	c := NewUnixClient("cat", sock, "s3cret")
	ctx := context.Background()
	const base = "/_kigumi/cap/catalog.v1/entities/user/"

	var out map[string]any
	if err := c.GetJSON(ctx, base+"default/alice", &out); err != nil || out["kind"] != "User" {
		t.Fatalf("known user: %v %v", out, err)
	}
	var se *StatusError
	err := c.GetJSON(ctx, base+"default/bob", &out)
	if !errors.As(err, &se) || se.Code != 404 || !strings.Contains(err.Error(), `"code":"entity_not_found"`) {
		t.Errorf("unknown user: %v", err)
	}
	if err := NewUnixClient("cat", sock, "wrong").GetJSON(ctx, base+"default/alice", &out); !errors.As(err, &se) || se.Code != 401 {
		t.Errorf("bad token: %v", err)
	}
}

// Core's own calls say they come from the trust root; a plugin's do not.
func TestCoreCallerIsTrustRoot(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Kigumi-Caller")+"="+r.Header.Get(TrustRootHeader))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c, err := NewURLClient("p", srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	var v any
	for _, caller := range []string{CoreCaller, "app"} {
		if err := c.GetJSONAs(context.Background(), caller, "/x", &v); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(got, " ") != "kigumi=true app=" {
		t.Errorf("%q", got)
	}
}
