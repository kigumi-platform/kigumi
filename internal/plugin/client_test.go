package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kigumi/kigumi/internal/testplugin"
)

// startEcho runs the echo binary on a unix socket and returns the socket path.
func startEcho(t *testing.T, name, token string) string {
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
		if _, err := c.Manifest(context.Background()); err == nil {
			t.Errorf("%s: want error", name)
		}
		srv.Close()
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
