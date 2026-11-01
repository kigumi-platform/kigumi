// Package server is core's HTTP surface: its own /_kigumi endpoints and the
// reverse proxy to plugins.
package server

import (
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/kigumi/kigumi/internal/identity"
	"github.com/kigumi/kigumi/internal/registry"
)

// Options configures the server.
type Options struct {
	Registry *registry.Registry
	Signer   *identity.Signer
	Auth     Authenticator // nil means AnonymousAuth
	Logger   *slog.Logger  // nil discards logs

	// GuestAccess lets requests without a logged-in user in as identity.Guest().
	GuestAccess bool
}

type server struct {
	reg     *registry.Registry
	signer  *identity.Signer
	auth    Authenticator
	log     *slog.Logger
	guest   bool
	metrics *metrics
	promH   http.Handler
	jwksH   http.Handler
}

// New returns the core HTTP handler.
func New(opts Options) http.Handler {
	s := &server{
		reg:    opts.Registry,
		signer: opts.Signer,
		auth:   opts.Auth,
		log:    opts.Logger,
		guest:  opts.GuestAccess,
	}
	if s.auth == nil {
		s.auth = AnonymousAuth{}
	}
	if s.log == nil {
		s.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	promReg := prometheus.NewRegistry()
	s.metrics = newMetrics(promReg, s.reg)
	s.promH = promhttp.HandlerFor(promReg, promhttp.HandlerOpts{})
	s.jwksH = s.signer.JWKSHandler()
	return http.HandlerFunc(s.route)
}

// route dispatches in match order. Add new route families before the
// /api<mount> and <mount> proxy cases.
func (s *server) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if !cleanPath(p) {
		writeError(w, http.StatusBadRequest, "bad_path", "path must not contain empty or dot segments")
		return
	}
	switch {
	case p == "/_kigumi/health" && isGetOrHead(r):
		s.handleHealth(w, r)
	case p == "/_kigumi/plugins" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.reg.States())
	case p == "/_kigumi/nav" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.navItems())
	case p == "/_kigumi/jwks" && isGetOrHead(r):
		s.jwksH.ServeHTTP(w, r)
	case p == "/_kigumi/metrics" && r.Method == http.MethodGet:
		s.promH.ServeHTTP(w, r)
	case p == pluginCapPrefix || strings.HasPrefix(p, pluginCapPrefix+"/"):
		s.pluginCapability(w, r)
	case p == "/_kigumi" || strings.HasPrefix(p, "/_kigumi/"):
		notFound(w)
	case p == browserCapPrefix || strings.HasPrefix(p, browserCapPrefix+"/"):
		s.browserCapability(w, r)
	case p == "/api" || strings.HasPrefix(p, "/api/"):
		s.serveMount(w, r, strings.TrimPrefix(p, "/api"))
	default:
		if p == "/" && r.Method == http.MethodGet {
			if _, ok := s.reg.ByMount(p); !ok {
				s.handleRoot(w)
				return
			}
		}
		s.serveMount(w, r, p)
	}
}

func isGetOrHead(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// serveMount proxies to the plugin mounted at path. During boot it answers
// 503 instead when a plugin that is not registered yet owns a longer mount
// matching path (so a registered parent mount does not take its requests), and
// 404 when no plugin serves path.
func (s *server) serveMount(w http.ResponseWriter, r *http.Request, path string) {
	e, ok := s.reg.ByMount(path)
	if pending := s.reg.Pending(path); pending != "" && (!ok || len(pending) > len(e.Mount)) {
		writeError(w, http.StatusServiceUnavailable, "starting", "core is starting")
		return
	}
	if !ok {
		notFound(w)
		return
	}
	s.proxy(w, r, e)
}

// cleanPath reports whether the decoded path is absolute and free of empty,
// "." and ".." segments. One trailing slash is allowed.
func cleanPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	rest := strings.TrimSuffix(p[1:], "/")
	if rest == "" {
		return p == "/"
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "not found")
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	states := s.reg.States()
	plugins := make(map[string]registry.Status, len(states))
	ok := true
	for _, st := range states {
		plugins[st.Name] = st.Status
		if st.Status != registry.StatusReady {
			ok = false
		}
	}
	if ok {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "plugins": plugins})
}

type navItem struct {
	Label string `json:"label"`
	Icon  string `json:"icon"`
	Order int    `json:"order"`
	Path  string `json:"path"`
}

func (s *server) navItems() []navItem {
	items := []navItem{}
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil || e.Manifest.UI == nil || e.Manifest.UI.Nav == nil {
			continue
		}
		n := e.Manifest.UI.Nav
		items = append(items, navItem{
			Label: n.Label,
			Icon:  n.Icon,
			Order: n.Order,
			Path:  strings.TrimRight(e.Mount, "/") + "/" + strings.TrimLeft(e.Manifest.UI.Entry, "/"),
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		if items[i].Label != items[j].Label {
			return items[i].Label < items[j].Label
		}
		return items[i].Path < items[j].Path
	})
	return items
}

var rootTmpl = template.Must(template.New("root").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kigumi</title></head>
<body><h1>kigumi</h1><ul>
{{range .}}<li><a href="{{.Path}}">{{.Label}}</a></li>
{{end}}</ul></body></html>
`))

func (s *server) handleRoot(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := rootTmpl.Execute(w, s.navItems()); err != nil {
		s.log.Warn("render root page", "error", err)
	}
}
