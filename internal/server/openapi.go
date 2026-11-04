package server

import (
	"io/fs"
	"net/http"
	"slices"
	"sort"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

const openapiPrefix = "/_kigumi/openapi/"

type apiDoc struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Group   string `json:"group"`
	Version string `json:"version,omitempty"`
	Spec    string `json:"spec"`
	Base    string `json:"base,omitempty"`
}

// openapiFile maps a published name (core.yml, catalog.v1.yml) to its file in
// apispec.FS.
func openapiFile(name string) (string, bool) {
	c, ok := strings.CutSuffix(name, ".yml")
	if !ok || c == "" || strings.ContainsAny(c, "/\\") {
		return "", false
	}
	if c == "core" {
		return "core/openapi.yml", true
	}
	return "capabilities/" + c + "/openapi.yml", true
}

// handleOpenAPI serves GET|HEAD /_kigumi/openapi/<name>, public like the
// documents in the repository.
func (s *server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, openapiPrefix)
	var data []byte
	if c, ok := strings.CutSuffix(name, ".browser.yml"); ok {
		d, ok := browserDocs()[c]
		if !ok {
			notFound(w)
			return
		}
		data = d.body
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
		if !ok || e.Manifest == nil || e.Manifest.API == nil || e.Manifest.API.OpenAPI == "" {
			continue
		}
		title := e.Name
		if e.Manifest.UI != nil && e.Manifest.UI.Nav != nil {
			title = e.Manifest.UI.Nav.Label
		}
		base := "/api" + strings.TrimRight(e.Mount, "/")
		docs = append(docs, apiDoc{
			Name:    e.Name,
			Title:   title,
			Group:   "plugin",
			Version: e.Manifest.Version,
			Spec:    base + e.Manifest.API.OpenAPI,
			Base:    base,
		})
		if !s.isAuthProvider(e.Name) {
			names = append(names, e.Name)
		}
	}
	if s.perms != nil && len(names) > 0 {
		if id == nil {
			s.permissionFailed(w, errNoIdentity)
			return
		}
		allowed, err := s.perms.Allowed(r.Context(), *id, names)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		kept := docs[:0]
		for _, d := range docs {
			if allowed[d.Name] || s.isAuthProvider(d.Name) {
				kept = append(kept, d)
			}
		}
		docs = kept
	}
	items := []apiDoc{{Name: "kigumi", Title: "kigumi core", Group: "core", Spec: openapiPrefix + "core.yml"}}
	items = append(items, s.browserAPIs()...)
	items = append(items, docs...)
	for _, c := range capabilityDocs() {
		items = append(items, apiDoc{Name: c, Title: c, Group: "capability", Spec: openapiPrefix + c + ".yml"})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// browserAPIs lists the browser versions of the capability contracts that
// mark one, for the capabilities a plugin provides.
func (s *server) browserAPIs() []apiDoc {
	var out []apiDoc
	for _, c := range capabilityDocs() {
		d, ok := browserDocs()[c]
		if !ok || slices.Contains(browserReserved, c) || graph.ManyProviders(c) {
			continue
		}
		if _, ok := s.reg.Provider(c); !ok {
			continue
		}
		out = append(out, apiDoc{Name: c, Title: d.title, Group: "browser", Spec: openapiPrefix + c + ".browser.yml", Base: browserCapPrefix + "/" + c})
	}
	return out
}
