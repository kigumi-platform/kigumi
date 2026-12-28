package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// Access log modes, as telemetry.log.access.mode.
const (
	accessAll    = "all"
	accessErrors = "errors"
	accessOff    = "off"
)

// accessInfo is what handlers learn of a request for its access line.
type accessInfo struct {
	subject string // who made it: the identity's sub, or the calling plugin
	// id is the identity the request was made as, when core knows it;
	// caller is the plugin that called, by its token. The audit trail's
	// actor is made from them.
	id     *identity.Identity
	caller string
	// audit is the audit trail's record of the request, when its
	// operation is audited. rid, method, route and source say which
	// request it was, for the events of what core decided in it.
	audit        *auditCall
	rid          string
	method       string
	route        string
	source       *specaudit.Source
	plugin       string // the plugin it was forwarded to
	pluginRoute  string // that plugin's route, from X-Kigumi-Route
	system       bool   // a plugin's own capability call
	trace        trace.SpanContext
	bytesWritten int64
}

type accessKey struct{}

// access is the request's accessInfo, or nil outside route.
func access(ctx context.Context) *accessInfo {
	a, _ := ctx.Value(accessKey{}).(*accessInfo)
	return a
}

// noteIdentity records who made the request, for its access line and the
// audit trail.
func noteIdentity(r *http.Request, id *identity.Identity) {
	if a := access(r.Context()); a != nil && id != nil && id.Subject != "" {
		a.subject, a.id = id.Subject, id
	}
}

// accessWriter counts the bytes of an answer and keeps its status.
type accessWriter struct {
	http.ResponseWriter
	info *accessInfo
	code int
}

func (w *accessWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *accessWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.info.bytesWritten += int64(n)
	return n, err
}

// Flush lets streams through, as the events watch.
func (w *accessWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *accessWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// quietRoutes are logged at debug: polled all the time, by machines.
var quietRoutes = map[string]bool{"GET " + devPath: true, "GET /_kigumi/health": true, "GET /_kigumi/metrics": true}

// logAccess writes the access line of a request core took under its
// route pattern, as telemetry.log.access.mode says.
func (s *server) logAccess(r *http.Request, pattern, rid string, w *accessWriter, start time.Time) {
	code := w.code
	if code == 0 {
		code = http.StatusOK
	}
	if s.accessMode == accessOff || (s.accessMode == accessErrors && code < 400) {
		return
	}
	a := w.info
	level := slog.LevelInfo
	if quietRoutes[pattern] || (a.system && code < 400) { // routine chatter; errors stay visible
		level = slog.LevelDebug
	}
	ctx := r.Context()
	if !s.accessLog.Enabled(ctx, level) {
		return
	}
	if a.trace.IsValid() {
		ctx = trace.ContextWithSpanContext(ctx, a.trace) // for trace_id and span_id
	}
	ua := truncateUA(r.UserAgent())
	// Keys are OpenTelemetry's semantic conventions, and kigumi's own
	// under kigumi.; docs/operations/logs.md's log schema lists them.
	attrs := []slog.Attr{
		slog.String("http.request.method", r.Method), slog.String("url.path", r.URL.Path), slog.String("http.route", pattern),
	}
	if a.plugin != "" {
		attrs = append(attrs, slog.String("kigumi.plugin", a.plugin))
	}
	if a.pluginRoute != "" {
		attrs = append(attrs, slog.String("kigumi.route", a.pluginRoute))
	}
	if a.subject != "" {
		attrs = append(attrs, slog.String("user.id", a.subject))
	}
	// The address and browser as much as audit.sourceIp keeps them:
	// with it off, neither.
	ip := s.keptIP(clientIP(r))
	if ip == "" {
		ua = ""
	}
	attrs = append(attrs,
		slog.String("client.address", ip),
		slog.Int("http.response.status_code", code), slog.Int64("http.response.body.size", a.bytesWritten),
		slog.Float64("http.server.request.duration", time.Since(start).Seconds()),
		slog.String("user_agent.original", ua), slog.String("request_id", rid))
	s.accessLog.LogAttrs(ctx, level, "access", attrs...)
}
