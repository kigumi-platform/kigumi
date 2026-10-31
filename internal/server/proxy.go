package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httputil"
	"regexp"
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
	status int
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
		s.metrics.requests.WithLabelValues(*label, strconv.Itoa(code)).Inc()
		s.metrics.duration.WithLabelValues(*label).Observe(d.Seconds())
		s.log.Info("proxied request",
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
	switch s.reg.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		writeError(sw, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+e.Name+" is not available")
		return
	}
	s.forward(sw, r, forwardSpec{target: e, id: id, rid: rid, unreachableCode: "plugin_unreachable"})
}

// forwardSpec parameterises forward.
type forwardSpec struct {
	target          *registry.Entry
	id              *identity.Identity // nil means anonymous
	rid             string
	path            string // outgoing path below the target base path; empty keeps the request path
	caller          string // calling plugin, sent as X-Kigumi-Caller when non-empty
	unreachableCode string // error code for transport failures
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

	rp := &httputil.ReverseProxy{
		Transport: e.Client.Transport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(e.Client.Target())
			if f.path != "" {
				pr.Out.URL.Path = strings.TrimRight(e.Client.Target().Path, "/") + f.path
				pr.Out.URL.RawPath = ""
			}
			pr.SetXForwarded()
			h := pr.Out.Header
			h.Del("Authorization")
			if e.Token != "" {
				// Lets the plugin tell core's requests from anyone else's.
				h.Set("Authorization", "Bearer "+e.Token)
			}
			for k := range h {
				if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Kigumi-") {
					delete(h, k)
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
