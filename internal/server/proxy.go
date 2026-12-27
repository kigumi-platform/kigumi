package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// statusWriter records the response status and passes flushing through.
type statusWriter struct {
	http.ResponseWriter
	status    int
	forwarded bool // the request was handed to a plugin
	system    bool // a plugin's own capability call, made without a user identity
	// route is the plugin's route pattern for the request, as its
	// X-Kigumi-Route said; "" when it did not say.
	route string
	// capability and caller are set on a capability call once its
	// provider is known: who called which capability of whom.
	capability, caller string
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
			s.metrics.requests.WithLabelValues(*label, sw.route, strconv.Itoa(code)).Inc()
			if !isStream(r) {
				observe(s.metrics.duration.WithLabelValues(*label, sw.route), r, d)
			}
		}
		if sw.capability != "" {
			s.metrics.capRequests.WithLabelValues(sw.capability, sw.caller, *label, strconv.Itoa(code)).Inc()
		}
		if a := access(r.Context()); a != nil {
			a.plugin, a.pluginRoute, a.system = *label, sw.route, sw.system
		}
		tracing.Annotate(r.Context(), attribute.String("kigumi.plugin", *label), attribute.String("kigumi.request_id", rid))
		if sw.route != "" {
			tracing.PluginRoute(r.Context(), *label, sw.route)
		}
	}
	return sw, rid, label, finish
}

// proxy authenticates the request and forwards it to the plugin e.
func (s *server) proxy(w http.ResponseWriter, r *http.Request, e *registry.Entry) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()
	*label = e.Name

	if publicPath(e, r) {
		if !s.servable(sw, r, e) {
			return
		}
		s.forward(sw, r, forwardSpec{target: e, rid: rid, public: true, unreachableCode: "plugin_unreachable"})
		return
	}

	id, err := s.authenticate(r)
	if err != nil {
		s.authFailedFor(sw, r, err)
		return
	}
	isAuth := s.isAuthProvider(e.Name)
	id, ok := s.requireIdentity(sw, r, id, isAuth || s.isChooser(e, r.URL.Path))
	if !ok {
		return
	}
	if id != nil && !inScope(sw, r.Method, id, e.Name) {
		return
	}
	if s.perms() != nil && !isAuth && id != nil && !s.pluginAllowed(sw, r, id, e) {
		return
	}
	if !s.servable(sw, r, e) {
		return
	}
	s.forward(sw, r, forwardSpec{target: e, id: id, rid: rid, unreachableCode: "plugin_unreachable"})
}

// servable reports whether e takes traffic, writing a 503 when it does not.
func (s *server) servable(w http.ResponseWriter, r *http.Request, e *registry.Entry) bool {
	switch s.reg.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
		return true
	}
	s.gatewayError(w, r, e.Name, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+e.Name+" is not available")
	return false
}

// publicPath reports whether r is a GET or HEAD of one of e's public paths.
// Those are served without a user, like the ui.v1 assets: no auth, no
// plugin.access, and only allowlisted headers either way. API paths
// (/api<mount>) are never public.
func publicPath(e *registry.Entry, r *http.Request) bool {
	p := r.URL.Path
	if !isGetOrHead(r) || e.Manifest == nil || p == "/api" || strings.HasPrefix(p, "/api/") {
		return false
	}
	rel, ok := strings.CutPrefix(p, strings.TrimRight(e.Mount, "/"))
	return ok && strings.HasPrefix(rel, "/") && e.Manifest.IsPublic(rel)
}

// pluginAllowed checks plugin.access for id on e. It returns false after
// writing a 403 or, when the provider cannot answer, a 503.
func (s *server) pluginAllowed(w http.ResponseWriter, r *http.Request, id *identity.Identity, e *registry.Entry) bool {
	if id == nil { // callers skip the check for exempt anonymous requests
		s.permissionFailed(w, errors.New("no identity"))
		return false
	}
	allowed, err := s.perms().Allowed(r.Context(), *id, []string{e.Name})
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
	s.notice(w, r, http.StatusForbidden, s.pluginLabel(e.Name), "You are not allowed to use this page. Contact your admins if you need access.", false)
	return false
}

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
	path            string    // outgoing path below the target base path; empty keeps the request path
	caller          string    // calling plugin, sent as X-Kigumi-Caller when non-empty
	trustRoot       bool      // the caller is in the trust root, sent as X-Kigumi-Trust-Root
	chain           []string  // a capability call's chain, for its identity while it is in flight
	parent          *inFlight // the request it was called while answering, which it must be done before
	unreachableCode string    // error code for transport failures
	public          bool      // a public asset: only allowlisted headers cross in either direction
	anonymous       bool      // an x-kigumi-anonymous operation: no cookies cross in either direction
	webhook         bool      // an x-kigumi-webhook operation: the sender's Authorization crosses as X-Kigumi-Webhook-Authorization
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
	// The time limit runs from when the plugin has the whole request to when
	// its answer starts: how long the rest takes is the client's to say.
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	r = r.WithContext(ctx)
	call := &inFlight{chain: f.chain}
	wait := &answerWait{call: call, parent: f.parent, limit: s.callTimeout, cancel: cancel}
	defer wait.stop()
	if r.ContentLength == 0 || r.Body == nil || f.public {
		wait.start()
	} else {
		r.Body = &sentBody{ReadCloser: r.Body, sent: wait.start}
	}
	var token string
	if f.id != nil {
		var jti string
		var err error
		token, jti, err = s.signer.SignID(*f.id, e.Name, time.Now())
		if err != nil {
			s.log.Error("sign identity", "plugin", e.Name, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal error")
			return
		}
		s.chains.add(jti, call)
		defer s.chains.remove(jti)
	}

	adm := s.breakers.admit(w, r, e.Name, isStream(r), e.Client.ReadyReplicas())
	if adm == nil {
		return
	}
	defer adm.release()
	if isStream(r) {
		// A stream lasts until the browser leaves: core shutting down ends
		// it, with the event hub's, so the HTTP server need not wait for it.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			select {
			case <-s.hub.closed:
				cancel()
			case <-ctx.Done():
			}
		}()
		r = r.WithContext(ctx)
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
				// The client as core found it, past trusted proxies, not
				// core's peer: plugins believe core, not the caller.
				h.Set("X-Forwarded-For", clientIP(r))
				stripCookies(h, s.foreignAuthCookies(e))
				if f.anonymous {
					h.Del("Cookie")
				}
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
			if a := pr.In.Header.Get("Authorization"); f.webhook && a != "" {
				// A webhook's sender, such as a registry, may hold its
				// shared secret only in Authorization: the provider checks
				// it, under a name no one mistakes for kigumi's own.
				h.Set("X-Kigumi-Webhook-Authorization", a)
			}
			h.Set("X-Forwarded-Prefix", e.Mount)
			h.Set("X-Request-Id", f.rid)
			if token != "" {
				h.Set("X-Kigumi-Identity", token)
			}
			if f.caller != "" {
				h.Set("X-Kigumi-Caller", f.caller)
			}
			if f.trustRoot {
				h.Set(plugin.TrustRootHeader, "true")
			}
			if !isStream(r) {
				h.Set(plugin.TimeoutHeader, strconv.FormatInt(max(wait.left().Milliseconds(), 1), 10))
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			wait.stop()
			adm.record(gatewayFailure(resp.StatusCode), true)
			// The plugin's route for the metrics, never the client's to see.
			route := resp.Header.Get(routeHeader)
			resp.Header.Del(routeHeader)
			if sw, ok := w.(*statusWriter); ok {
				sw.route = s.routeLabels.label(e.Name, route)
			}
			if f.anonymous {
				// A call that is nobody's neither starts nor ends a session.
				resp.Header.Del("Set-Cookie")
				return nil
			}
			if !f.public {
				s.endOtherSessions(r, e, resp)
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
			// Public files hold nothing per user. Sandboxed frames have an
			// opaque origin, so their module scripts are cross-origin loads.
			resp.Header.Set("Access-Control-Allow-Origin", "*")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			timedOut := errors.Is(context.Cause(ctx), errCallTimeout)
			canceled := !timedOut && errors.Is(err, context.Canceled) && req.Context().Err() != nil
			// One given little time, as the rest of its chain took it, is
			// not to blame for it.
			adm.record(true, !canceled && !(timedOut && wait.short()))
			if canceled {
				s.log.Debug("client canceled proxied request", "plugin", e.Name, "request_id", f.rid)
			} else {
				s.log.Warn("plugin unreachable", "plugin", e.Name, "request_id", f.rid, "error", err)
			}
			if timedOut || errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
				s.gatewayError(w, req, e.Name, http.StatusGatewayTimeout, "plugin_timeout", "plugin "+e.Name+" timed out")
				return
			}
			s.gatewayError(w, req, e.Name, http.StatusBadGateway, f.unreachableCode, "plugin "+e.Name+" is unreachable")
		},
	}
	rp.ServeHTTP(w, r)
}

// errCallTimeout is why a request whose answer did not start in time ends.
var errCallTimeout = errors.New("the time limit for the call is over")

// answerWait ends a forwarded request whose answer has not started in time.
type answerWait struct {
	call, parent *inFlight
	limit        time.Duration
	cancel       context.CancelCauseFunc

	mu      sync.Mutex
	timer   *time.Timer
	given   time.Duration
	ends    time.Time
	stopped bool
}

// start begins the wait, once.
func (a *answerWait) start() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped || a.timer != nil {
		return
	}
	now := time.Now()
	a.given = a.parent.timeLeft(now, a.limit)
	a.ends = now.Add(a.given)
	a.call.setDeadline(a.ends)
	a.timer = time.AfterFunc(a.given, func() { a.cancel(errCallTimeout) })
}

// stop ends the wait: the answer started, or the request is over. What the
// plugin calls from here on has the full limit again.
func (a *answerWait) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	if a.timer != nil {
		a.timer.Stop()
	}
	a.call.setDeadline(time.Time{})
}

// left is how long the plugin has.
func (a *answerWait) left() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		return time.Until(a.ends)
	}
	return a.parent.timeLeft(time.Now(), a.limit)
}

// short reports whether it was given less than half of the limit.
func (a *answerWait) short() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.given < a.limit/2
}

// sentBody is a request's body that calls sent when it was read to its end
// or closed.
type sentBody struct {
	io.ReadCloser
	sent func()
}

func (b *sentBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.sent()
	}
	return n, err
}

func (b *sentBody) Close() error {
	b.sent()
	return b.ReadCloser.Close()
}

// isStream reports whether r asks for an event stream, which lasts
// minutes and so counts against the bulkhead's stream cap.
func isStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// authFailed answers a failed authentication; it fails closed.
func (s *server) authFailed(w http.ResponseWriter, err error) { s.authFailedFor(w, nil, err) }

// authFailedFor is authFailed for r, which a browser may open a page with:
// it then gets words instead of the error body.
func (s *server) authFailedFor(w http.ResponseWriter, r *http.Request, err error) {
	if writeRateLimited(w, err) || writeCredentialError(w, err) {
		return
	}
	s.log.Warn("authentication unavailable", "error", err)
	if r != nil && opensPage(r) {
		s.signinDown(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "auth_unavailable", "authentication unavailable")
}

// requireIdentity decides whether a request may proceed with the identity
// the authenticator found. It returns false after writing a response when it
// must not. A request without an identity proceeds anonymously only when
// exempt (an auth provider's mount or the login chooser, so that login
// works); otherwise UI routes are redirected to the login page (8) with next
// set to the page asked for, and /api/* and /_kigumi/* answer 401.
func (s *server) requireIdentity(w http.ResponseWriter, r *http.Request, id *identity.Identity, exempt bool) (*identity.Identity, bool) {
	if id != nil || exempt {
		return id, true
	}
	if r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/_kigumi/") {
		if login := s.loginTarget(s.logins()); login != nil {
			// login is the sign-in page of a plugin or core.
			// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
			http.Redirect(w, r, withNext(*login, r.URL.RequestURI()), http.StatusFound)
			return nil, false
		}
	}
	writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
	return nil, false
}

// withNext adds next to the login URL u.
func withNext(u, next string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "next=" + url.QueryEscape(next)
}

// isAuthProvider reports whether the graph names plugin name as a provider of
// auth.v1.
func (s *server) isAuthProvider(name string) bool {
	return s.reg.Provides(name, authCapability)
}

// isChooser reports whether path, a request to plugin e, is the login chooser:
// <ui.v1 provider mount>/login.
func (s *server) isChooser(e *registry.Entry, path string) bool {
	p, ok := s.reg.Provider(uiCapability)
	return ok && p == e && path == chooserPath(p)
}

// chooserPath is where the ui.v1 provider p serves the login chooser.
func chooserPath(p *registry.Entry) string {
	return strings.TrimRight(p.Mount, "/") + "/login"
}

// foreignAuthCookies returns core's own cookies and the session cookie
// names declared by auth providers other than target, minus those target
// declares itself: the cookies that must not reach target.
func (s *server) foreignAuthCookies(target *registry.Entry) map[string]bool {
	own := authCookies(target)
	strip := map[string]bool{}
	for _, c := range coreCookies {
		strip[c] = true
	}
	for _, n := range s.reg.Providers(authCapability) {
		if n == target.Name {
			continue
		}
		e, ok := s.reg.Get(n)
		if !ok {
			continue
		}
		for _, c := range authCookies(e) {
			if !slices.Contains(own, c) {
				strip[c] = true
			}
		}
	}
	return strip
}

// endOtherSessions keeps one sign-in per browser. When an auth provider's
// response starts a session (sets one of its own cookies), the cookies of
// every other auth provider are expired and core's session ends, so an
// earlier guest or password session is not left behind. A POST to a
// provider's logout path expires the cookies of every auth provider and ends
// core's session, so signing out leads to the sign-in page instead of
// falling back to an older session. Server-side sessions of providers that
// lose their cookie are no longer reachable and end at their own expiry.
func (s *server) endOtherSessions(r *http.Request, e *registry.Entry, resp *http.Response) {
	if !s.isAuthProvider(e.Name) {
		return
	}
	set := map[string]bool{}
	started := false
	own := authCookies(e)
	for _, c := range resp.Cookies() {
		set[c.Name] = true
		if slices.Contains(own, c.Name) && c.Value != "" && c.MaxAge >= 0 && (c.Expires.IsZero() || c.Expires.After(time.Now())) {
			started = true
		}
	}
	logout := r.Method == http.MethodPost && e.Manifest.UI != nil && e.Manifest.UI.Logout != "" &&
		r.URL.Path == mountJoin(e, e.Manifest.UI.Logout)
	if !logout && !started {
		return
	}
	cookies := s.authProviderCookies(r, func(p *registry.Entry, name string) bool {
		// The provider's own answer decides about its cookies.
		return set[name] || !logout && (p.Name == e.Name || slices.Contains(own, name))
	})
	if token := sessionToken(r); token != "" && s.sessions != nil {
		if _, err := s.sessions.Delete(token); err != nil {
			s.log.Error("end session", "error", err)
		}
		cookies = append(cookies, expireCookie(r, sessionCookieName(r), "/"))
	}
	for _, c := range cookies {
		resp.Header.Add("Set-Cookie", c.String())
	}
}

// stripCookies removes the cookies named in strip from h's Cookie header,
// leaving it untouched when none of them is present.
func stripCookies(h http.Header, strip map[string]bool) {
	lines := h.Values("Cookie")
	found := false
	filterCookies(lines, func(n string) bool { found = found || strip[n]; return false })
	if !found {
		return
	}
	h.Del("Cookie")
	for _, l := range filterCookies(lines, func(n string) bool { return !strip[n] }) {
		h.Add("Cookie", l)
	}
}
