package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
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

// gatewayError writes core's answer for a plugin it cannot reach or will
// not call now (status 502, 503 or 504): the error body, or, to a browser
// opening a page, a page saying so with a way to try again, as a person
// reads it rather than JSON. r may be nil, for the error body.
func gatewayError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if r == nil || !opensPage(r) {
		writeError(w, status, code, message)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	what := "This page is not available right now."
	switch code {
	case "plugin_busy":
		what = "This page is busy right now."
	case "plugin_timeout":
		what = "This page took too long to answer."
	}
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Not available</title></head>
<body><h1>Not available</h1><p>`+what+` Try again in a moment; if it stays this way, tell your kigumi admins.</p>
<p><a href="">Try again</a> · <a href="/">Back to start</a></p></body></html>
`)
}

// opensPage reports whether r is a browser opening a page, as opposed to a
// page's script or a client calling an API: a GET or HEAD outside /api
// that accepts HTML.
func opensPage(r *http.Request) bool {
	p := r.URL.Path
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && p != "/api" && !strings.HasPrefix(p, "/api/") &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}
