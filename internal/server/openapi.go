package server

import (
	"io/fs"
	"net/http"
	"slices"
	"sort"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

const openapiPrefix = "/_kigumi/openapi/"

type apiDoc struct {
	Name    string `json:"name"`
	Plugin  string `json:"plugin,omitempty"` // the plugin that serves it
	Title   string `json:"title"`
	Group   string `json:"group"`
	Version string `json:"version,omitempty"`
	Spec    string `json:"spec"`
	Base    string `json:"base,omitempty"`
}

// openapiFile maps a published name (core.yml, plugin.yml, catalog.v1.yml) to its file in
// apispec.FS.
func openapiFile(name string) (string, bool) {
	c, ok := strings.CutSuffix(name, ".yml")
	if !ok || c == "" || strings.ContainsAny(c, "/\\") {
		return "", false
	}
	if c == "core" || c == "plugin" {
		return c + "/openapi.yml", true
	}
	return "capabilities/" + c + "/openapi.yml", true
}

// handleOpenAPI serves GET|HEAD /_kigumi/openapi/<name>, public like the
// documents in the repository.
func (s *server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var data []byte
	if c, ok := strings.CutSuffix(name, ".browser.yml"); ok {
		src, ok := browserCapabilities()[c]
		p, provided := s.reg.Provider(c)
		if !ok || !provided {
			notFound(w)
			return
		}
		var err error
		if data, err = deriveBrowserDoc(c, pluginTitle(p), src); err != nil {
			s.log.Error("derive browser API document", "capability", c, "error", err)
			writeError(w, http.StatusInternalServerError, "internal", "cannot build the document")
			return
		}
	} else {
		file, ok := openapiFile(name)
		if !ok {
			notFound(w)
			return
		}
		var err error
		if data, err = fs.ReadFile(apispec.FS, file); err != nil {
			notFound(w)
			return
		}
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data)
}

// capabilityDocs lists the embedded capability contracts by name.
func capabilityDocs() []string {
	dirs, _ := fs.ReadDir(apispec.FS, "capabilities")
	var out []string
	for _, d := range dirs {
		out = append(out, d.Name())
	}
	sort.Strings(out)
	return out
}

// handleAPIs lists the OpenAPI documents the caller may read: core's, those of
// the plugins it may use (as for the nav) that declare api.openapi, and the
// capability contracts.
func (s *server) handleAPIs(w http.ResponseWriter, r *http.Request) {
	id, ok := s.navIdentity(w, r)
	if !ok {
		return
	}
	var docs []apiDoc
	var names []string
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil {
			continue
		}
		n := len(docs)
		docs = append(docs, s.browserAPIs(e)...)
		if a := e.Manifest.API; a != nil && a.OpenAPI != "" {
			base := "/api" + strings.TrimRight(e.Mount, "/")
			docs = append(docs, apiDoc{
				Name:    e.Name,
				Plugin:  e.Name,
				Title:   pluginTitle(e),
				Group:   "plugin",
				Version: e.Manifest.Version,
				Spec:    base + a.OpenAPI,
				Base:    base,
			})
		}
		if len(docs) > n && !s.isAuthProvider(e.Name) {
			names = append(names, e.Name)
		}
	}
	if s.perms() != nil && len(names) > 0 {
		if id == nil {
			s.permissionFailed(w, errNoIdentity)
			return
		}
		allowed, err := s.perms().Allowed(r.Context(), *id, names)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		docs = slices.DeleteFunc(docs, func(d apiDoc) bool {
			return !allowed[d.Plugin] && !s.isAuthProvider(d.Plugin)
		})
	}
	items := []apiDoc{
		{Name: "kigumi", Title: "kigumi core", Group: "core", Spec: openapiPrefix + "core.yml"},
		{Name: "plugin", Title: "kigumi plugin protocol", Group: "core", Spec: openapiPrefix + "plugin.yml"},
	}
	items = append(items, docs...)
	for _, c := range capabilityDocs() {
		items = append(items, apiDoc{Name: c, Title: c, Group: "capability", Spec: openapiPrefix + c + ".yml"})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// browserAPIs lists the APIs browsers reach through the capabilities e
// provides at /api/_cap/<capability>, for the capabilities whose contract is
// marked for browsers. They are e's API to its users, so they carry its title.
func (s *server) browserAPIs(e *registry.Entry) []apiDoc {
	var out []apiDoc
	for _, c := range e.Manifest.Provides {
		if _, ok := browserCapabilities()[c]; !ok || slices.Contains(browserReserved, c) || graph.ManyProviders(c) {
			continue
		}
		if p, ok := s.reg.Provider(c); !ok || p.Name != e.Name {
			continue
		}
		out = append(out, apiDoc{
			Name:    c,
			Plugin:  e.Name,
			Title:   pluginTitle(e),
			Group:   "plugin",
			Version: e.Manifest.Version,
			Spec:    openapiPrefix + c + ".browser.yml",
			Base:    browserCapPrefix + "/" + c,
		})
	}
	return out
}

// pluginTitle names a plugin for people: kigumi.yml's title, else its nav
// label (kigumi.yml's, if it sets one), else its manifest title, else its
// name.
func pluginTitle(e *registry.Entry) string {
	if e.Title != "" {
		return e.Title
	}
	if e.Nav != nil && e.Nav.Label != "" {
		return e.Nav.Label
	}
	if e.Manifest != nil && e.Manifest.UI != nil && e.Manifest.UI.Nav != nil && e.Manifest.UI.Nav.Label != "" {
		return e.Manifest.UI.Nav.Label
	}
	if e.Manifest != nil && e.Manifest.Title != "" {
		return e.Manifest.Title
	}
	return e.Name
}
