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

// proxy authenticates the request and forwards it to the plugin e.
func (s *server) proxy(w http.ResponseWriter, r *http.Request, e *registry.Entry) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}

	rid := r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(rid) {
		rid = newRequestID()
	}
	sw.Header().Set("X-Request-Id", rid)

	defer func() {
		d := time.Since(start)
		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		s.metrics.requests.WithLabelValues(e.Name, strconv.Itoa(code)).Inc()
		s.metrics.duration.WithLabelValues(e.Name).Observe(d.Seconds())
		s.log.Info("proxied request",
			"method", r.Method, "path", r.URL.Path, "plugin", e.Name,
			"status", code, "duration", d, "request_id", rid)
	}()

	id, err := s.auth.Authenticate(r)
	if err != nil {
		writeError(sw, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	switch s.reg.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		writeError(sw, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+e.Name+" is not available")
		return
	}
	var token string
	if id != nil {
		token, err = s.signer.Sign(*id, e.Name, time.Now())
		if err != nil {
			s.log.Error("sign identity", "plugin", e.Name, "error", err)
			writeError(sw, http.StatusInternalServerError, "internal_error", "internal error")
			return
		}
	}

	rp := &httputil.ReverseProxy{
		Transport: e.Client.Transport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(e.Client.Target())
			pr.SetXForwarded()
			h := pr.Out.Header
			h.Del("Authorization")
			for k := range h {
				if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Kigumi-") {
					delete(h, k)
				}
			}
			h.Set("X-Forwarded-Prefix", e.Mount)
			h.Set("X-Request-Id", rid)
			if token != "" {
				h.Set("X-Kigumi-Identity", token)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				s.log.Debug("client canceled proxied request", "plugin", e.Name, "request_id", rid)
			} else {
				s.log.Warn("plugin unreachable", "plugin", e.Name, "request_id", rid, "error", err)
			}
			writeError(w, http.StatusBadGateway, "plugin_unreachable", "plugin "+e.Name+" is unreachable")
		},
	}
	rp.ServeHTTP(sw, r)
}
