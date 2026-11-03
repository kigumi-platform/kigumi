package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kigumi/kigumi/internal/graph"
	"github.com/kigumi/kigumi/internal/identity"
	"github.com/kigumi/kigumi/internal/manifest"
	"github.com/kigumi/kigumi/internal/plugin"
	"github.com/kigumi/kigumi/internal/registry"
)

type uiOpts struct {
	guest      bool
	auth       Authenticator
	ui         *manifest.UI // the shell's ui section
	unready    bool         // registered but never healthy
	unregister bool         // in the graph, never added to the registry
	handler    http.HandlerFunc
	closed     bool // provider's listener is closed
}

// uiSetup builds a ui.v1 provider "shell" at /home over an httptest server.
func uiSetup(t *testing.T, o uiOpts) http.Handler {
	t.Helper()
	g, err := graph.Resolve([]graph.Node{{Name: "shell", Mount: "/home", Provides: []string{"ui.v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	h := o.handler
	if h == nil {
		h = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	}
	srv := httptest.NewServer(h)
	if o.closed {
		srv.Close()
	} else {
		t.Cleanup(srv.Close)
	}
	if !o.unregister {
		c, err := plugin.NewURLClient("shell", srv.URL, "tok-shell")
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: "shell", Mount: "/home", Manifest: &manifest.Manifest{Version: "1.0.0", UI: o.ui}, Client: c, Token: "tok-shell"})
		if !o.unready {
			reg.SetHealth("shell", true, nil)
		}
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Registry: reg, Signer: signer, Auth: o.auth, GuestAccess: o.guest})
}

func TestUIAssetForwarding(t *testing.T) {
	var got *http.Request
	h := uiSetup(t, uiOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("ETag", `"e1"`)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Set-Cookie", "leak=1")
		w.Header().Set("X-Secret", "1")
		if r.Header.Get("If-None-Match") == `"e1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write([]byte("body{}"))
	}})
	hdr := map[string]string{
		"Cookie": "s=1", "Authorization": "Basic YTpi", "X-Kigumi-Identity": "x",
		"X-Forwarded-For": "1.2.3.4", "If-None-Match": `"zzz"`, "Accept": "text/css",
	}
	rec := do(h, "GET", "/_kigumi/ui/kit.css", hdr)
	if rec.Code != 200 || rec.Body.String() != "body{}" {
		t.Fatalf("status = %d body %q", rec.Code, rec.Body.String())
	}
	if got.URL.Path != "/_kigumi/cap/ui.v1/kit.css" {
		t.Errorf("path = %s", got.URL.Path)
	}
	if a := got.Header.Get("Authorization"); a != "Bearer tok-shell" {
		t.Errorf("Authorization = %q", a)
	}
	for _, k := range []string{"Cookie", "X-Kigumi-Identity", "X-Kigumi-Caller", "X-Forwarded-For", "X-Forwarded-Host"} {
		if v := got.Header.Get(k); v != "" {
			t.Errorf("%s forwarded: %q", k, v)
		}
	}
	if got.Header.Get("If-None-Match") != `"zzz"` || got.Header.Get("Accept") != "text/css" {
		t.Errorf("allowlisted headers lost: %v", got.Header)
	}
	if got.Header.Get("X-Request-Id") == "" || got.Header.Get("X-Forwarded-Prefix") != "/home" {
		t.Errorf("core headers missing: %v", got.Header)
	}

	r := rec.Result()
	if r.Header.Get("Content-Type") != "text/css" || r.Header.Get("ETag") != `"e1"` || r.Header.Get("Cache-Control") != "no-cache" ||
		r.Header.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Errorf("headers = %v", r.Header)
	}
	if r.Header.Get("Set-Cookie") != "" || r.Header.Get("X-Secret") != "" {
		t.Errorf("leaked headers: %v", r.Header)
	}
	if r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("nosniff missing: %v", r.Header)
	}

	rec = do(h, "GET", "/_kigumi/ui/kit.css", map[string]string{"If-None-Match": `"e1"`})
	if rec.Code != http.StatusNotModified {
		t.Errorf("conditional status = %d", rec.Code)
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("304 headers = %v", rec.Header())
	}
}

func TestUIAssetErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		o    uiOpts
		code int
		err  string
	}{
		{"unregistered", uiOpts{unregister: true}, 503, "provider_unavailable"},
		{"not ready", uiOpts{unready: true}, 503, "provider_unavailable"},
		{"down", uiOpts{closed: true}, 502, "provider_unreachable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := do(uiSetup(t, c.o), "GET", "/_kigumi/ui/kit.css", nil)
			if rec.Code != c.code || errCode(t, rec) != c.err {
				t.Errorf("status = %d body %s", rec.Code, rec.Body)
			}
		})
	}

	t.Run("no provider", func(t *testing.T) {
		h, _ := setup(t, nil, spec{name: "app", mount: "/app"})
		rec := do(h, "GET", "/_kigumi/ui/kit.css", nil)
		if rec.Code != 404 || errCode(t, rec) != "capability_not_found" {
			t.Errorf("status = %d body %s", rec.Code, rec.Body)
		}
	})
}

func TestUIAssetRouting(t *testing.T) {
	h := uiSetup(t, uiOpts{})
	for _, c := range [][2]string{
		{"POST", "/_kigumi/ui/kit.css"},
		{"GET", "/_kigumi/ui/"},
		{"GET", "/_kigumi/ui"},
	} {
		rec := do(h, c[0], c[1], nil)
		if rec.Code != 404 || errCode(t, rec) != "not_found" {
			t.Errorf("%s %s = %d %s", c[0], c[1], rec.Code, rec.Body)
		}
	}
}

func TestUIAssetPublic(t *testing.T) {
	// No session, guest off, and an auth provider that would reject everyone.
	h := uiSetup(t, uiOpts{auth: staticAuth{nil}})
	rec := do(h, "GET", "/_kigumi/ui/shell.js", nil)
	if rec.Code != 200 {
		t.Errorf("status = %d location %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRootRedirectsToShell(t *testing.T) {
	for _, c := range []struct {
		name string
		o    uiOpts
		want string // Location, empty for the list page
	}{
		{"ready with ui", uiOpts{ui: &manifest.UI{Entry: "/"}}, "/home/"},
		{"no ui section", uiOpts{}, ""},
		{"not ready", uiOpts{ui: &manifest.UI{Entry: "/"}, unready: true}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := do(uiSetup(t, c.o), "GET", "/", nil)
			if c.want == "" {
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<h1>kigumi</h1>") {
					t.Errorf("status = %d body %s", rec.Code, rec.Body)
				}
				return
			}
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != c.want {
				t.Errorf("status = %d location %q", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

func TestUIAssetHead(t *testing.T) {
	var method string
	h := uiSetup(t, uiOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("ETag", `"e1"`)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Set-Cookie", "leak=1")
		w.Write([]byte("body{}"))
	}})
	rec := do(h, "HEAD", "/_kigumi/ui/kit.css", nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if method != "HEAD" {
		t.Errorf("provider method = %q", method)
	}
	r := rec.Result()
	if r.Header.Get("Content-Type") != "text/css" || r.Header.Get("ETag") != `"e1"` || r.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("headers = %v", r.Header)
	}
	if r.Header.Get("Set-Cookie") != "" || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", r.Header)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %q", rec.Body)
	}
}

func TestUIAssetDropsRequestBody(t *testing.T) {
	type seen struct {
		body    string
		length  int64
		te      []string
		trailer http.Header
		hdr     http.Header
	}
	for _, c := range []struct {
		name string
		req  func() *http.Request
	}{
		{"content-length", func() *http.Request {
			r := httptest.NewRequest("GET", "/_kigumi/ui/kit.css", strings.NewReader("x"))
			r.ContentLength = 1
			return r
		}},
		{"chunked with trailer", func() *http.Request {
			r := httptest.NewRequest("GET", "/_kigumi/ui/kit.css", strings.NewReader("x"))
			r.ContentLength = -1
			r.TransferEncoding = []string{"chunked"}
			r.Trailer = http.Header{"Cookie": {"s=1"}}
			return r
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got seen
			h := uiSetup(t, uiOpts{handler: func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got = seen{string(b), r.ContentLength, r.TransferEncoding, r.Trailer.Clone(), r.Header.Clone()}
				w.WriteHeader(http.StatusOK)
			}})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, c.req())
			if rec.Code != 200 {
				t.Fatalf("status = %d", rec.Code)
			}
			if got.body != "" || got.length != 0 {
				t.Errorf("body %q length %d reached provider", got.body, got.length)
			}
			if len(got.te) != 0 || got.hdr.Get("Transfer-Encoding") != "" || got.hdr.Get("Trailer") != "" {
				t.Errorf("transfer encoding %v / headers %v reached provider", got.te, got.hdr)
			}
			if len(got.trailer) != 0 {
				t.Errorf("trailers reached provider: %v", got.trailer)
			}
		})
	}
}

func TestUIAssetDropsResponseTrailer(t *testing.T) {
	h := uiSetup(t, uiOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Trailer", "Set-Cookie")
		w.Write([]byte("body{}"))
		w.Header().Set("Set-Cookie", "leak=1")
	}})
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/_kigumi/ui/kit.css")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "body{}" {
		t.Errorf("body = %q", b)
	}
	if len(resp.Trailer) != 0 || resp.Header.Get("Trailer") != "" {
		t.Errorf("trailer reached client: %v / %v", resp.Trailer, resp.Header)
	}
}
