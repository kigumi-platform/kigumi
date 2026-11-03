package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kigumi/kigumi/internal/identity"
	"github.com/kigumi/kigumi/internal/registry"
)

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// statusWriter records the response status and passes flushing through.
type statusWriter struct {
	http.ResponseWriter
	status    int
	forwarded bool // the request was handed to a plugin
	system    bool // a plugin's own capability call, made without a user identity
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails on supported platforms
	return hex.EncodeToString(b)
}

// observe starts request-id handling, metrics and request logging. The
// returned label is the plugin name recorded by the deferred finish; callers
// set it once the target plugin is known.
func (s *server) observe(w http.ResponseWriter, r *http.Request) (sw *statusWriter, rid string, label *string, finish func()) {
	start := time.Now()
	sw = &statusWriter{ResponseWriter: w}
	rid = r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(rid) {
		rid = newRequestID()
	}
	sw.Header().Set("X-Request-Id", rid)
	label = new(string)
	*label = "unknown"
	finish = func() {
		d := time.Since(start)
		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		if sw.forwarded { // answers core gave itself (401, 503, ...) are not plugin traffic
			s.metrics.requests.WithLabelValues(*label, strconv.Itoa(code)).Inc()
			s.metrics.duration.WithLabelValues(*label).Observe(d.Seconds())
		}
		level := slog.LevelInfo
		if sw.system && code < 400 { // routine plugin chatter; errors stay visible
			level = slog.LevelDebug
		}
		s.log.Log(r.Context(), level, "proxied request",
			"method", r.Method, "path", r.URL.Path, "plugin", *label,
			"status", code, "duration", d, "request_id", rid)
	}
	return sw, rid, label, finish
}

// proxy authenticates the request and forwards it to the plugin e.
func (s *server) proxy(w http.ResponseWriter, r *http.Request, e *registry.Entry) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()
	*label = e.Name

	id, err := s.auth.Authenticate(r)
	if err != nil {
		s.authFailed(sw, err)
		return
	}
	authProvider, _ := s.reg.Provider(authCapability)
	id, ok := s.applyGuestPolicy(sw, r, id, authProvider == e)
	if !ok {
		return
	}
	if s.perms != nil && authProvider != e && !s.pluginAllowed(sw, r, id, e) {
		return
	}
	switch s.reg.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		writeError(sw, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+e.Name+" is not available")
		return
	}
	s.forward(sw, r, forwardSpec{target: e, id: id, rid: rid, unreachableCode: "plugin_unreachable"})
}

// pluginAllowed checks plugin.access for id on e. It returns false after
// writing a 403 or, when the provider cannot answer, a 503.
func (s *server) pluginAllowed(w http.ResponseWriter, r *http.Request, id *identity.Identity, e *registry.Entry) bool {
	if id == nil { // only the exempt auth mount may be anonymous
		s.permissionFailed(w, errors.New("no identity"))
		return false
	}
	allowed, err := s.perms.Allowed(r.Context(), *id, []string{e.Name})
	if err != nil {
		s.permissionFailed(w, err)
		return false
	}
	if allowed[e.Name] {
		return true
	}
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusForbidden, "forbidden", "access to plugin "+e.Name+" is not allowed")
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, forbiddenPage)
	return false
}

const forbiddenPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Forbidden</title></head>
<body><h1>Forbidden</h1><p>You are not allowed to use this page.</p><p><a href="/">Back to start</a></p></body></html>
`

// permissionFailed answers a permission check that could not be decided; it
// fails closed.
func (s *server) permissionFailed(w http.ResponseWriter, err error) {
	s.log.Warn("permission check unavailable", "error", err)
	writeError(w, http.StatusServiceUnavailable, "permission_unavailable", "permission check unavailable")
}

// forwardSpec parameterises forward.
type forwardSpec struct {
	target          *registry.Entry
	id              *identity.Identity // nil means anonymous
	rid             string
	path            string // outgoing path below the target base path; empty keeps the request path
	caller          string // calling plugin, sent as X-Kigumi-Caller when non-empty
	unreachableCode string // error code for transport failures
	public          bool   // a public asset: only allowlisted headers cross in either direction
}

// publicRequestHeaders pass from the browser to a public asset request;
// everything else, cookies and Authorization included, is dropped.
var publicRequestHeaders = []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since"}

// publicResponseHeaders pass from the provider back to the browser.
// Content-Security-Policy only restricts what a response may do, so passing
// it can never widen access; ui-shell sends one with SVG logos.
var publicResponseHeaders = []string{"Content-Type", "Content-Length", "Content-Encoding", "Etag", "Last-Modified", "Cache-Control", "Content-Security-Policy"}

// noTrailerBody clears the response trailers the transport populates when the
// body is fully read, so none reach the browser.
type noTrailerBody struct {
	io.ReadCloser
	resp *http.Response
}

func (b *noTrailerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.resp.Trailer = nil
	}
	return n, err
}

// forward signs the identity for the target and reverse-proxies r to it,
// stripping credentials and client-supplied X-Kigumi-* headers.
func (s *server) forward(w http.ResponseWriter, r *http.Request, f forwardSpec) {
	e := f.target
	var token string
	if f.id != nil {
		var err error
		token, err = s.signer.Sign(*f.id, e.Name, time.Now())
		if err != nil {
			s.log.Error("sign identity", "plugin", e.Name, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal error")
			return
		}
	}

	if sw, ok := w.(*statusWriter); ok {
		sw.forwarded = true
	}
	rp := &httputil.ReverseProxy{
		Transport: e.Client.Transport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(e.Client.Target())
			if f.path != "" {
				pr.Out.URL.Path = strings.TrimRight(e.Client.Target().Path, "/") + f.path
				pr.Out.URL.RawPath = ""
			}
			h := pr.Out.Header
			if f.public {
				h = http.Header{}
				for _, k := range publicRequestHeaders {
					if v, ok := pr.In.Header[k]; ok {
						h[k] = v
					}
				}
				pr.Out.Header = h
				// An asset fetch has no request body: nothing from the
				// browser's body or trailers may reach the provider.
				pr.Out.Body = http.NoBody
				pr.Out.ContentLength = 0
				pr.Out.TransferEncoding = nil
				pr.Out.Trailer = nil
			} else {
				pr.SetXForwarded()
			}
			h.Del("Authorization")
			if e.Token != "" {
				// Lets the plugin tell core's requests from anyone else's.
				h.Set("Authorization", "Bearer "+e.Token)
			}
			for _, hdr := range []http.Header{h, pr.Out.Trailer} {
				for k := range hdr {
					if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Kigumi-") {
						delete(hdr, k)
					}
				}
			}
			h.Set("X-Forwarded-Prefix", e.Mount)
			h.Set("X-Request-Id", f.rid)
			if token != "" {
				h.Set("X-Kigumi-Identity", token)
			}
			if f.caller != "" {
				h.Set("X-Kigumi-Caller", f.caller)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if !f.public {
				return nil
			}
			for k := range resp.Header {
				if !slices.Contains(publicResponseHeaders, http.CanonicalHeaderKey(k)) {
					delete(resp.Header, k)
				}
			}
			// The transport fills resp.Trailer again once the body hits EOF,
			// so clearing it up front is not enough.
			resp.Trailer = nil
			resp.Body = &noTrailerBody{ReadCloser: resp.Body, resp: resp}
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				s.log.Debug("client canceled proxied request", "plugin", e.Name, "request_id", f.rid)
			} else {
				s.log.Warn("plugin unreachable", "plugin", e.Name, "request_id", f.rid, "error", err)
			}
			writeError(w, http.StatusBadGateway, f.unreachableCode, "plugin "+e.Name+" is unreachable")
		},
	}
	rp.ServeHTTP(w, r)
}

// authFailed answers a failed authentication; it fails closed.
func (s *server) authFailed(w http.ResponseWriter, err error) {
	s.log.Warn("authentication unavailable", "error", err)
	writeError(w, http.StatusServiceUnavailable, "auth_unavailable", "authentication unavailable")
}

// applyGuestPolicy turns the authenticator's answer into the identity to
// forward. It returns false after writing a response when the request must not
// proceed. Only core makes guests, so a Guest flag set by the authenticator is
// cleared. exempt marks the auth provider's own mount, which stays reachable
// without an identity so that login works.
func (s *server) applyGuestPolicy(w http.ResponseWriter, r *http.Request, id *identity.Identity, exempt bool) (*identity.Identity, bool) {
	if id != nil {
		u := *id
		u.Guest = false
		return &u, true
	}
	if s.guest {
		g := identity.Guest()
		return &g, true
	}
	if exempt {
		return nil, true
	}
	if r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/_kigumi/") {
		if p, ok := s.reg.Provider(authCapability); ok && p.Manifest != nil && p.Manifest.UI != nil {
			http.Redirect(w, r, loginURL(p, r.URL.RequestURI()), http.StatusFound)
			return nil, false
		}
	}
	writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
	return nil, false
}

// loginPath is the auth provider's login page, without next.
func loginPath(p *registry.Entry) string {
	return strings.TrimRight(p.Mount, "/") + "/" + strings.TrimLeft(p.Manifest.UI.Entry, "/")
}

// loginURL is the auth provider's login page with next set to the page the
// user asked for.
func loginURL(p *registry.Entry, next string) string {
	u := loginPath(p)
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "next=" + url.QueryEscape(next)
}
