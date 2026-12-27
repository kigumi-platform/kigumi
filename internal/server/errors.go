package server

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// refusePluginToken answers a call without the token of a plugin core has
// added, and ends its connection. A plugin that starts can call before core
// has read its manifest: its token is right, so it is told to try again. While core's replicas get a new
// kigumi.yml one by one, an old one doesn't know a plugin the new one waits
// for: on a kept connection, the plugin would ask only the old one, forever.
func (s *server) refusePluginToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && s.reg.Starting(tok) {
		writeError(w, http.StatusServiceUnavailable, "starting", "core has not read this plugin's manifest yet")
		return
	}
	writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
}

// writeError writes the standard core error body.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{errorDetail{code, message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// gatewayError writes core's answer for plugin name, which it cannot reach
// or will not call now (status 502, 503 or 504): the error body, or, to a
// browser opening a page, a notice saying so with a way to try again, as a
// person reads it rather than JSON. r may be nil, for the error body.
func (s *server) gatewayError(w http.ResponseWriter, r *http.Request, name string, status int, code, message string) {
	if r == nil || !opensPage(r) {
		writeError(w, status, code, message)
		return
	}
	label := s.pluginLabel(name)
	what := label + " is not available right now."
	switch code {
	case "plugin_busy":
		what = label + " is busy right now."
	case "plugin_timeout":
		what = label + " took too long to answer."
	}
	s.notice(w, r, status, label, what+" Try again in a moment. If it keeps happening, contact your admins.", true)
}

// pluginLabel is how users know plugin name: its label in the sidebar, else
// its name.
func (s *server) pluginLabel(name string) string {
	if e, ok := s.reg.Get(name); ok {
		if n := e.NavEntry(); n != nil && n.Label != "" {
			return n.Label
		}
	}
	return name
}

// notice writes a page with status that says text under heading, with a
// link to try again when retry, and one back to the start. With a ui.v1
// provider ready it is drawn in the shell, so the top bar, the sidebar and
// the user menu stay and the notice takes the page's place; without one,
// as when the shell itself is down, it is a plain page.
func (s *server) notice(w http.ResponseWriter, r *http.Request, status int, heading, text string, retry bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	h, t := html.EscapeString(heading), html.EscapeString(text)
	links := `<a href="/">Back to start</a>`
	if retry {
		links = `<a href="">Try again</a> · ` + links
	}
	if s.shellReady() {
		_, _ = io.WriteString(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>`+h+`</title>
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script></head>
<body><kigumi-shell>
<div class="k-title"><h1>`+h+`</h1></div>
<div class="k-banner k-tone-warning" role="alert">`+t+`</div>
<p>`+links+`</p>
</kigumi-shell></body></html>
`)
		return
	}
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>`+h+`</title></head>
<body><h1>`+h+`</h1><p>`+t+`</p>
<p>`+links+`</p></body></html>
`)
}

// shellReady reports whether a ui.v1 provider takes traffic, so a page core
// writes can load the shell from /_kigumi/ui/.
func (s *server) shellReady() bool {
	p, ok := s.reg.Provider(uiCapability)
	if !ok {
		return false
	}
	switch s.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
		return true
	}
	return false
}

// opensPage reports whether r is a browser opening a page, as opposed to a
// page's script or a client calling an API: a GET or HEAD outside /api
// that accepts HTML.
func opensPage(r *http.Request) bool {
	p := r.URL.Path
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && p != "/api" && !strings.HasPrefix(p, "/api/") &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}
