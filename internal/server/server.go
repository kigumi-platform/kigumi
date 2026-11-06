// Package server is core's HTTP surface: its own /_kigumi endpoints and the
// reverse proxy to plugins.
package server

import (
	"context"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// Options configures the server.
type Options struct {
	Registry *registry.Registry
	Signer   *identity.Signer
	Auth     Authenticator // nil means AnonymousAuth
	Logger   *slog.Logger  // nil discards logs

	// Permissions, when set, checks plugin.access before proxying to a plugin
	// and when building the nav.
	Permissions *PermissionChecker
}

type server struct {
	reg     *registry.Registry
	signer  *identity.Signer
	auth    Authenticator
	log     *slog.Logger
	perms   *PermissionChecker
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
		perms:  opts.Permissions,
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
		s.handleNav(w, r)
	case p == "/_kigumi/me" && r.Method == http.MethodGet:
		s.handleMe(w, r)
	case p == "/_kigumi/apis" && r.Method == http.MethodGet:
		s.handleAPIs(w, r)
	case strings.HasPrefix(p, openapiPrefix) && isGetOrHead(r):
		s.handleOpenAPI(w, r)
	case p == "/_kigumi/jwks" && isGetOrHead(r):
		s.jwksH.ServeHTTP(w, r)
	case p == "/_kigumi/metrics" && r.Method == http.MethodGet:
		s.promH.ServeHTTP(w, r)
	case p == permissionsPath && r.Method == http.MethodGet:
		s.handlePermissions(w, r)
	case (p == providersPrefix || strings.HasPrefix(p, providersPrefix+"/")) && r.Method == http.MethodGet:
		s.handleProviders(w, r)
	case p == pluginCapPrefix || strings.HasPrefix(p, pluginCapPrefix+"/"):
		s.pluginCapability(w, r)
	case strings.HasPrefix(p, uiPrefix) && len(p) > len(uiPrefix) && isGetOrHead(r):
		s.uiAsset(w, r)
	case p == "/_kigumi" || strings.HasPrefix(p, "/_kigumi/"):
		notFound(w)
	case p == browserCapPrefix || strings.HasPrefix(p, browserCapPrefix+"/"):
		s.browserCapability(w, r)
	case p == "/api" || strings.HasPrefix(p, "/api/"):
		s.serveMount(w, r, strings.TrimPrefix(p, "/api"))
	default:
		if p == "/" && r.Method == http.MethodGet {
			if _, ok := s.reg.ByMount(p); !ok {
				s.handleRoot(w, r)
				return
			}
		}
		s.serveMount(w, r, p)
	}
}

var errNoIdentity = errors.New("no identity")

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

// navEntry is a nav item and the plugin it belongs to.
type navEntry struct {
	plugin string
	item   navItem
}

func (s *server) navEntries() []navEntry {
	var entries []navEntry
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil || e.Manifest.UI == nil || e.Manifest.UI.Nav == nil {
			continue
		}
		n := e.Manifest.UI.Nav
		entries = append(entries, navEntry{st.Name, navItem{
			Label: n.Label,
			Icon:  n.Icon,
			Order: n.Order,
			Path:  strings.TrimRight(e.Mount, "/") + "/" + strings.TrimLeft(e.Manifest.UI.Entry, "/"),
		}})
	}
	return entries
}

// navItems lists the nav items id may see: all of them without a permission
// checker, else those of plugins plugin.access allows (the auth
// providers stay listed, as they stay reachable). A nil id is anonymous. It
// fails closed.
func (s *server) navItems(ctx context.Context, id *identity.Identity) ([]navItem, error) {
	entries := s.navEntries()
	if s.perms != nil {
		var names []string
		for _, e := range entries {
			if !s.isAuthProvider(e.plugin) {
				names = append(names, e.plugin)
			}
		}
		allowed := map[string]bool{}
		if len(names) > 0 {
			if id == nil {
				return nil, errNoIdentity
			}
			var err error
			if allowed, err = s.perms.Allowed(ctx, *id, names); err != nil {
				return nil, err
			}
		}
		entries = slices.DeleteFunc(entries, func(e navEntry) bool {
			return !allowed[e.plugin] && !s.isAuthProvider(e.plugin)
		})
	}
	items := make([]navItem, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.item)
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
	return items, nil
}

// navIdentity authenticates the requester for a nav listing. With no
// permission checker nothing depends on who asks and it returns (nil, true).
// It returns false after writing a response when the request must not proceed.
func (s *server) navIdentity(w http.ResponseWriter, r *http.Request) (*identity.Identity, bool) {
	if s.perms == nil {
		return nil, true
	}
	id, err := s.auth.Authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return nil, false
	}
	return s.requireIdentity(w, r, id, false)
}

func (s *server) handleNav(w http.ResponseWriter, r *http.Request) {
	id, ok := s.navIdentity(w, r)
	if !ok {
		return
	}
	items, err := s.navItems(r.Context(), id)
	if err != nil {
		s.permissionFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

var rootTmpl = template.Must(template.New("root").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kigumi</title></head>
<body><h1>kigumi</h1><ul>
{{range .}}<li><a href="{{.Path}}">{{.Label}}</a></li>
{{end}}</ul></body></html>
`))

const permissionUnavailablePage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kigumi</title></head>
<body><h1>Permissions unavailable</h1><p>Access could not be checked. Try again shortly.</p></body></html>
`

func (s *server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.reg.Provider(uiCapability); ok && p.Manifest != nil && p.Manifest.UI != nil {
		switch s.reg.Status(p.Name) {
		case registry.StatusReady, registry.StatusDegraded:
			http.Redirect(w, r, strings.TrimRight(p.Mount, "/")+"/", http.StatusFound)
			return
		}
	}
	id, ok := s.navIdentity(w, r)
	if !ok {
		return
	}
	items, err := s.navItems(r.Context(), id)
	if err != nil {
		s.log.Warn("permission check unavailable", "error", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, permissionUnavailablePage)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := rootTmpl.Execute(w, items); err != nil {
		s.log.Warn("render root page", "error", err)
	}
}
