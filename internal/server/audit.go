package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/session"
	kspec "kigumi.sadman.xyz/kigumi/spec"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// Audit is what core records in its audit trail, and how (Options.Audit).
type Audit struct {
	Log *audit.Log
	// Refuse answers an audited action 503 audit_unavailable while the log
	// cannot take its event, before anything is done; else it goes on,
	// unrecorded.
	Refuse bool
	// Source is how much of the caller's address events hold:
	// AuditSourceFull, AuditSourceTruncated or AuditSourceOff, which
	// leaves out the user agent too.
	Source string
	// Sensitive are permissions whose granted checks are recorded too;
	// every denial is.
	Sensitive []string
	// Holds are the legal holds, which /_kigumi/audit/holds lists, places
	// and releases.
	Holds *audit.Holds
}

// Audit.Source values, as audit.sourceIp.
const (
	AuditSourceFull      = "full"
	AuditSourceTruncated = "truncated"
	AuditSourceOff       = "off"
)

const (
	// auditBodyMax is how much of a request's body core reads for the
	// fields its event takes; a longer body is passed on whole, and the
	// event goes without them.
	auditBodyMax = 1 << 20
	// auditAnswerMax is how much of an answer core keeps for its event.
	auditAnswerMax = 64 << 10
	// auditValueMax bounds each string an event takes from a request.
	auditValueMax = 256
	// auditRepeatWindow is how long a decision recorded is not recorded
	// again: a page asking the same check on every load would bury the
	// rest.
	auditRepeatWindow = 5 * time.Minute
)

// auditCall is the audit trail's record of a request whose operation is
// audited, filled in as core serves it.
type auditCall struct {
	op     kspec.OperationAudit
	params map[string]string // the path's parameters, by name
	body   []byte            // the request's body, when its fields are needed and it fit
	// actor and data are what the handler knows that the request does not
	// say, such as who signed in.
	actor *specaudit.Actor
	data  map[string]any
	// correlation is the event's correlationId when the operation declares
	// none.
	correlation string
	// start is when core began serving the request.
	start time.Time
	// skip is set by a handler for a request that did nothing to record,
	// such as a sign-out without a session.
	skip bool
}

// auditOps are the operations core records itself (emitter core), by
// where they are served.
type auditOps struct {
	core map[string]auditOp // core's own, by "METHOD /path" as its routes name them
	caps []auditOp          // capabilities', matched by path
	// every is every capability operation, audited or not, to name the
	// one a plugin was refused.
	every []auditOp
}

type auditOp struct {
	op         kspec.OperationAudit
	capability string
	re         *regexp.Regexp
	names      []string // the path's parameters, in order
}

var templateParam = regexp.MustCompile(`\{([^}/]+)\}`)

var auditIndex = sync.OnceValue(func() auditOps {
	out := auditOps{core: map[string]auditOp{}}
	for _, op := range kspec.OperationAudits() {
		if op.Owner != "core" && op.Owner != "plugin" {
			out.every = append(out.every, auditOp{op: op, capability: op.Owner, re: templateRE(op.Path)})
		}
		if op.Type == "" || op.Emitter != "core" {
			continue
		}
		var names []string
		for _, m := range templateParam.FindAllStringSubmatch(op.Path, -1) {
			names = append(names, m[1])
		}
		a := auditOp{op: op, re: templateRE(op.Path), names: names}
		if op.Owner == "core" {
			out.core[op.Method+" "+op.Path] = a
			continue
		}
		if op.Owner == "plugin" {
			continue
		}
		a.capability = op.Owner
		out.caps = append(out.caps, a)
	}
	return out
})

// templateRE matches the paths of an OpenAPI path template, each parameter
// a group.
func templateRE(path string) *regexp.Regexp {
	// QuoteMeta escapes the braces, which the parameters are named in.
	quoted := strings.NewReplacer(`\{`, "{", `\}`, "}").Replace(regexp.QuoteMeta(path))
	return regexp.MustCompile("^" + templateParam.ReplaceAllString(quoted, `([^/]+)`) + "$")
}

// recordRefusal records that core refused plugin caller a call of
// capability, with the error code it answered, once in auditRepeatWindow
// for the same plugin, capability and reason.
func (s *server) recordRefusal(r *http.Request, caller, capability, outPath, code string) {
	if s.audit == nil || !s.refusals.first(caller+"\x00"+capability+"\x00"+code) {
		return
	}
	operation := r.Method
	for _, a := range auditIndex().every {
		if a.capability == capability && a.op.Method == r.Method && a.re.MatchString(outPath) {
			operation += " " + strings.TrimPrefix(a.op.Path, pluginCapPrefix+"/"+capability)
			break
		}
	}
	rec := audit.Record{Type: "core.plugin.access", Outcome: "denied", Reason: reasonOf(code), Actor: actorOf(nil, caller),
		Resource: &specaudit.Resource{Type: "capability", ID: capability}, Data: map[string]any{"operation": operation},
		Source: s.auditSource(r), Request: auditRequest(r, access(r.Context()), pluginCapPrefix+"/"+capability)}
	s.writeAudit(r.Context(), rec)
}

// auditCallFor is the record to keep of r, served by the route pattern,
// or nil when its operation is not one core records.
func (s *server) auditCallFor(r *http.Request, pattern string) *auditCall {
	if s.audit == nil {
		return nil
	}
	idx := auditIndex()
	var a auditOp
	var path string
	switch pattern {
	case pluginCapPrefix + "/", browserCapPrefix + "/":
		prefix := pluginCapPrefix
		if pattern == browserCapPrefix+"/" {
			prefix = browserCapPrefix
		}
		capability, _, out, ok := splitCapability(r.URL.Path, prefix)
		if !ok {
			return nil
		}
		i := slices.IndexFunc(idx.caps, func(c auditOp) bool {
			return c.capability == capability && c.op.Method == r.Method && c.re.MatchString(out)
		})
		if i < 0 {
			return nil
		}
		a, path = idx.caps[i], out
	default:
		var ok bool
		if a, ok = idx.core[pattern]; !ok {
			return nil
		}
		path = r.URL.Path
	}
	call := &auditCall{op: a.op, params: map[string]string{}, start: time.Now()}
	if m := a.re.FindStringSubmatch(path); m != nil {
		for i, n := range a.names {
			call.params[n] = m[i+1]
		}
	}
	return call
}

// auditGate is what route does for an audited request before serving it:
// refuse it when the log cannot take its event and audit.onFailure says
// refuse, else keep what of its body the event needs. It reports whether
// to serve the request.
func (s *server) auditGate(w http.ResponseWriter, r *http.Request, call *auditCall) bool {
	if err := s.audit.Log.Ready(); err != nil {
		s.log.Error("audit log cannot take events", "error", err, "type", call.op.Type, "refused", s.audit.Refuse)
		if s.audit.Refuse && !slices.Contains(kspec.AuditNeverRefused, call.op.Type) {
			s.metrics.auditRefused.Inc()
			writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "this action cannot be recorded in the audit trail now, so it was not done; try again later")
			return false
		}
	}
	if !refersTo(call.op, "$body.") || r.Body == nil {
		return true
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, auditBodyMax+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "cannot read the request")
		return false
	}
	if len(head) <= auditBodyMax {
		call.body = head
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	return true
}

func refersTo(op kspec.OperationAudit, prefix string) bool {
	if strings.HasPrefix(op.Correlation, prefix) {
		return true
	}
	for _, m := range []map[string]string{op.Resource, op.Data} {
		for _, v := range m {
			if strings.HasPrefix(v, prefix) {
				return true
			}
		}
	}
	return false
}

// auditWriter keeps an audited request's status and the start of its
// answer.
type auditWriter struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (w *auditWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	if room := auditAnswerMax - w.body.Len(); room > 0 {
		w.body.Write(b[:min(len(b), room)])
	}
	return w.ResponseWriter.Write(b)
}

func (w *auditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// noteAuditActor tells the audit trail who acted, for a request that does
// not carry it, such as the sign-in it completes, and data the handler
// knows.
func noteAuditActor(r *http.Request, actor *specaudit.Actor, data map[string]any) {
	a := access(r.Context())
	if a == nil || a.audit == nil {
		return
	}
	if actor != nil {
		a.audit.actor = actor
	}
	if a.audit.data == nil {
		a.audit.data = map[string]any{}
	}
	for k, v := range data {
		a.audit.data[k] = v
	}
}

// recordCall writes the event of an audited request, once it was served.
func (s *server) recordCall(r *http.Request, info *accessInfo, w *auditWriter) {
	call := info.audit
	if call.skip {
		return
	}
	code := w.code
	if code == 0 {
		code = http.StatusOK
	}
	rec := audit.Record{Type: call.op.Type, Outcome: "success", Source: s.auditSource(r), Request: auditRequest(r, info, call.op.Path)}
	rec.Request.Status = code
	if !call.start.IsZero() {
		rec.Request.DurationMS = time.Since(call.start).Milliseconds()
	}
	switch {
	case code == http.StatusUnauthorized, code == http.StatusForbidden, code == http.StatusTooManyRequests:
		rec.Outcome = "denied"
	case code >= 400:
		rec.Outcome = "failure"
	}
	if rec.Outcome != "success" {
		rec.Reason = errorCode(w.body.Bytes(), code)
	}
	rec.Actor = actorOf(info.id, info.caller)
	if call.actor != nil {
		rec.Actor = *call.actor
	}
	var answer map[string]any
	if rec.Outcome == "success" && refersTo(call.op, "$response.") {
		answer = topFields(w.body.Bytes())
	}
	body := topFields(call.body)
	resolve := func(v string) any {
		where, name, ok := strings.Cut(strings.TrimPrefix(v, "$"), ".")
		if !strings.HasPrefix(v, "$") || !ok {
			return v
		}
		switch where {
		case "path":
			return call.params[name]
		case "query":
			return r.URL.Query().Get(name)
		case "body":
			return body[name]
		case "response":
			return answer[name]
		}
		return nil
	}
	if call.op.Resource != nil {
		res := &specaudit.Resource{Type: call.op.Resource["type"]}
		for k, dst := range map[string]*string{"kind": &res.Kind, "namespace": &res.Namespace, "name": &res.Name, "id": &res.ID, "owner": &res.Owner} {
			if v, ok := call.op.Resource[k]; ok {
				s, _ := resolve(v).(string)
				*dst = clip(s)
			}
		}
		rec.Resource = res
	}
	data := map[string]any{}
	for k, v := range call.op.Data {
		if x := resolve(v); x != nil && x != "" {
			data[k] = x
		}
	}
	for k, v := range call.data {
		data[k] = v
	}
	if call.op.Correlation != "" {
		// A value that is no correlation id, such as a run id too long,
		// leaves the event without one rather than unrecorded.
		if c, _ := resolve(call.op.Correlation).(string); specaudit.CorrelationID.MatchString(c) {
			rec.CorrelationID = c
		}
	}
	if rec.CorrelationID == "" {
		rec.CorrelationID = call.correlation
	}
	t, _ := kspec.ContractAuditType(call.op.Type)
	rec.Data = fitData(t, data)
	s.writeAudit(r.Context(), rec)
}

// writeAudit writes recs, telling the log of each event lost. They wait for
// the disk once, together.
func (s *server) writeAudit(ctx context.Context, recs ...audit.Record) {
	if s.audit == nil || len(recs) == 0 {
		return
	}
	lost := func(err error, recs ...audit.Record) {
		for _, rec := range recs {
			s.log.Error("audit event not recorded", "type", rec.Type, "outcome", rec.Outcome, "sub", rec.Actor.Sub, "error", err)
		}
	}
	if len(recs) > 1 {
		// Events written together are written all or none, so one that is not
		// valid goes on its own, where it is refused and counted.
		recs = slices.DeleteFunc(recs, func(rec audit.Record) bool {
			if s.audit.Log.Check(rec) == nil {
				return false
			}
			if err := s.audit.Log.Write(ctx, rec); err != nil {
				lost(err, rec)
			}
			return true
		})
		if len(recs) == 0 {
			return
		}
	}
	if err := s.audit.Log.WriteAll(ctx, recs...); err != nil {
		lost(err, recs...)
	}
}

// actorOf is who acted: the identity the request was made as, through the
// plugin that called, or the plugin on its own, or nobody signed in.
func actorOf(id *identity.Identity, caller string) specaudit.Actor {
	var a specaudit.Actor
	switch {
	case id != nil && id.Plugin():
		a = specaudit.Actor{Type: "plugin", Sub: id.Subject, Credential: &specaudit.Credential{Type: "plugin"}}
		if caller != "" && pluginSubject(caller) != id.Subject {
			a.Via = []specaudit.Hop{{Plugin: caller, Subject: pluginSubject(caller)}}
		}
	case id != nil:
		a = specaudit.Actor{Type: "user", Sub: id.Subject, Groups: slices.Clone(id.Groups), Provider: id.IdP, Session: id.Session, Withheld: slices.Clone(id.Withheld)}
		if id.ServiceAccount() {
			a.Type = "serviceaccount"
		}
		switch {
		case id.Session != "":
			a.Credential = &specaudit.Credential{Type: "session"}
		case id.Credential != "":
			a.Credential = &specaudit.Credential{Type: "token", ID: clip(id.Credential)}
		}
		if caller != "" {
			a.Via = []specaudit.Hop{{Plugin: caller, Subject: pluginSubject(caller)}}
		}
	case caller != "":
		a = specaudit.Actor{Type: "plugin", Sub: pluginSubject(caller), Credential: &specaudit.Credential{Type: "plugin"}}
	default:
		a = specaudit.Actor{Type: "anonymous"}
	}
	return a
}

func pluginSubject(name string) string { return "plugin:default/" + name }

// sessionActor is the user of a session core keeps.
func sessionActor(x session.Session) specaudit.Actor {
	return specaudit.Actor{Type: "user", Sub: x.Identity.Subject, Groups: slices.Clone(x.Identity.Groups), Provider: x.Provider,
		Session: x.ID, Credential: &specaudit.Credential{Type: "session"}}
}

func auditRequest(r *http.Request, info *accessInfo, route string) *specaudit.Request {
	q := &specaudit.Request{ID: r.Header.Get("X-Request-Id"), Method: r.Method, Route: route}
	if info != nil && info.trace.HasTraceID() {
		q.TraceID = info.trace.TraceID().String()
	}
	return q
}

// auditSource is where r came from, as much as audit.sourceIp keeps.
func (s *server) auditSource(r *http.Request) *specaudit.Source {
	switch s.audit.Source {
	case AuditSourceOff:
		return nil
	case AuditSourceTruncated:
		return &specaudit.Source{IP: truncateIP(clientFrom(r).ip), UserAgent: clip(r.UserAgent())}
	}
	return &specaudit.Source{IP: clientFrom(r).ip, UserAgent: clip(r.UserAgent())}
}

// keptIP is ip as much as audit.sourceIp keeps, for logs as for events:
// an address left out of the trail is not written to the logs either.
func (s *server) keptIP(ip string) string {
	switch {
	case s.audit == nil:
		return ip
	case s.audit.Source == AuditSourceOff:
		return ""
	case s.audit.Source == AuditSourceTruncated:
		return truncateIP(ip)
	}
	return ip
}

// truncateIP keeps an address's network: a /24 of IPv4, a /48 of IPv6, as
// web analytics do to keep an address from naming one person.
func truncateIP(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	bits := 24
	if a.Is6() && !a.Is4In6() {
		bits = 48
	}
	p, _ := a.Unmap().Prefix(bits)
	return p.Addr().String()
}

// errorCode is the code of a kigumi error answer, as an event's reason, or
// one made of its status.
func errorCode(body []byte, code int) string {
	var e errorBody
	if json.Unmarshal(body, &e) == nil && e.Error.Code != "" {
		if r := reasonOf(e.Error.Code); r != "" {
			return r
		}
	}
	return reasonOf(strings.ReplaceAll(strings.ToLower(http.StatusText(code)), " ", "_"))
}

// reasonOf makes s an event's reason: lower case letters, digits and _.
func reasonOf(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9' && b.Len() > 0:
			b.WriteRune(r)
		case b.Len() > 0:
			b.WriteByte('_')
		}
		if b.Len() == 64 {
			break
		}
	}
	return strings.TrimRight(b.String(), "_")
}

// topFields reads a JSON object's top-level fields, nil for anything else.
func topFields(b []byte) map[string]any {
	if len(b) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// clip bounds a string an event takes from a request.
func clip(s string) string {
	if len(s) <= auditValueMax {
		return s
	}
	s = s[:auditValueMax]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// fitData keeps of data what t's schema allows, as its fields' types: a
// field the caller sent with another type, or one the schema does not
// name, is left out rather than making the event one the log refuses, and
// so the action unrecorded.
func fitData(t kspec.AuditType, data map[string]any) map[string]any {
	props, _ := t.Schema["properties"].(map[string]any)
	out := map[string]any{}
	for k, v := range data {
		p, _ := props[k].(map[string]any)
		if p == nil {
			continue
		}
		if x, ok := fitValue(p, v); ok {
			out[k] = x
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func fitValue(p map[string]any, v any) (any, bool) {
	switch p["type"] {
	case "string":
		s, ok := v.(string)
		if enum, has := p["enum"].([]any); has && !slices.Contains(enum, any(s)) {
			return nil, false
		}
		return clip(s), ok
	case "boolean":
		b, ok := v.(bool)
		return b, ok
	case "integer":
		switch n := v.(type) {
		case int:
			return int64(n), true
		case int64:
			return n, true
		case float64:
			if n == float64(int64(n)) {
				return int64(n), true
			}
		}
	case "array":
		items, _ := p["items"].(map[string]any)
		var in []any
		switch l := v.(type) {
		case []any:
			in = l
		case []string:
			for _, s := range l {
				in = append(in, s)
			}
		default:
			return nil, false
		}
		var out []any
		for _, x := range in[:min(len(in), 64)] {
			if y, ok := fitValue(items, x); ok {
				out = append(out, y)
			}
		}
		return out, true
	}
	return nil, false
}

// repeats remembers the decisions recorded lately, so one asked again and
// again is recorded once in auditRepeatWindow.
type repeats struct {
	mu   sync.Mutex
	seen map[string]time.Time
	now  func() time.Time
}

func newRepeats() *repeats { return &repeats{seen: map[string]time.Time{}, now: time.Now} }

// first reports whether key was not recorded within the window, and
// remembers it.
func (r *repeats) first(key string) bool {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.seen[key]; ok && now.Sub(t) < auditRepeatWindow {
		return false
	}
	if len(r.seen) > 100000 {
		for k, t := range r.seen {
			if now.Sub(t) >= auditRepeatWindow {
				delete(r.seen, k)
			}
		}
	}
	r.seen[key] = now
	return true
}

// recordAnswer records the decisions of an authorize answer a plugin
// asked for: see recordDecisions.
func (s *server) recordAnswer(ctx context.Context, id *identity.Identity, caller string, asked []checkName, body []byte, provider string) {
	if s.audit == nil {
		return
	}
	var out struct {
		Results []struct {
			Allow  bool   `json:"allow"`
			Reason string `json:"reason"`
		} `json:"results"`
	}
	if json.Unmarshal(body, &out) != nil || len(out.Results) != len(asked) {
		return
	}
	checks, allow, reasons := make([]check, len(asked)), make([]bool, len(asked)), make([]string, len(asked))
	for i, c := range asked {
		checks[i], allow[i], reasons[i] = check{Permission: c.Permission, Resource: c.Resource}, out.Results[i].Allow, out.Results[i].Reason
	}
	s.recordDecisions(ctx, id, caller, checks, allow, reasons, provider)
}

// recordDecisions records the permission decisions of one authorize call:
// every denial, and the grants of the permissions
// audit.sensitivePermissions names, each the first time in
// auditRepeatWindow, as pages ask the same checks on every load. One check
// is recorded with its resource; checks asked together, as a list is
// filtered, are one event per permission, answer and reason, with how many
// there were, so a list of thousands is not thousands of events. caller is
// the plugin that asked, "" for core.
func (s *server) recordDecisions(ctx context.Context, id *identity.Identity, caller string, checks []check, allow []bool, reasons []string, provider string) {
	if s.audit == nil {
		return
	}
	type group struct {
		c      check
		allow  bool
		reason string
		n      int
	}
	var groups []*group
	for i, c := range checks {
		if allow[i] && !slices.Contains(s.audit.Sensitive, c.Permission) {
			continue
		}
		k := slices.IndexFunc(groups, func(g *group) bool {
			return g.c.Permission == c.Permission && g.allow == allow[i] && g.reason == reasons[i]
		})
		if k < 0 {
			groups = append(groups, &group{c: c, allow: allow[i], reason: reasons[i]})
			k = len(groups) - 1
		}
		groups[k].n++
	}
	var recs []audit.Record
	for _, g := range groups {
		key := []string{caller, g.c.Permission, strconvBool(g.allow), g.reason}
		if id != nil {
			key = append(key, id.Subject)
		}
		var res *specaudit.Resource
		data := map[string]any{"permission": clip(g.c.Permission), "provider": provider}
		switch {
		case len(checks) > 1:
			key = append(key, "batch")
			if g.n > 1 {
				data["checks"] = int64(g.n)
			}
		case g.c.Resource != nil:
			key = append(key, g.c.Resource.Type, g.c.Resource.Ref)
			res = auditResource(*g.c.Resource)
		}
		if !s.decisions.first(strings.Join(key, "\x00")) {
			continue
		}
		rec := audit.Record{Type: "core.permission.check", Outcome: "success", Actor: actorOf(id, caller), Resource: res, Data: data}
		if !g.allow {
			rec.Outcome, rec.Reason = "denied", cmpReason(reasonOf(g.reason), "permission_denied")
		}
		if info := access(ctx); info != nil {
			rec.Request = &specaudit.Request{ID: info.rid, Method: info.method, Route: info.route}
			if info.trace.HasTraceID() {
				rec.Request.TraceID = info.trace.TraceID().String()
			}
			rec.Source = info.source
		}
		recs = append(recs, rec)
	}
	s.writeAudit(ctx, recs...)
}

// auditResource is the resource a permission check is about: a catalog
// entity, a plugin or another kind of thing by its ref.
func auditResource(r resource) *specaudit.Resource {
	switch r.Type {
	case "catalog-entity":
		if ref, err := entityref.Parse(r.Ref, ""); err == nil && ref.Kind != "" {
			return &specaudit.Resource{Type: "entity", Kind: clip(ref.Kind), Namespace: clip(ref.Namespace), Name: clip(ref.Name)}
		}
	case "plugin":
		return &specaudit.Resource{Type: "plugin", Name: clip(r.Ref)}
	}
	t := strings.ReplaceAll(reasonOf(r.Type), "_", "-")
	if t == "" {
		t = "resource"
	}
	return &specaudit.Resource{Type: t, ID: clip(r.Ref)}
}

func cmpReason(r, fallback string) string {
	if r == "" {
		return fallback
	}
	return r
}

func strconvBool(b bool) string {
	if b {
		return "allow"
	}
	return "deny"
}

// kspecAuditType is the declared type named t.
func kspecAuditType(t string) (kspec.AuditType, bool) { return kspec.ContractAuditType(t) }
