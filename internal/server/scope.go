package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/naming"
)

// An auth provider may narrow what a caller may do, as for a scoped API
// token: scopes say which plugins it may read or write (core enforces them
// on every request), and permissions are the only permissions any check
// may allow for it (core enforces them on every permission check, its own
// and plugins'). Empty means no limit. Neither ever adds to what the user
// may do.

const (
	maxScopes = 50

	scopeRead  = "read"
	scopeWrite = "write"
	// scopeCore names core's own API in scopes, such as the sessions API.
	scopeCore = "core"
)

var scopeRE = regexp.MustCompile(`^(\*|[a-z][a-z0-9-]{0,62}):(read|write)$`)

// checkScope checks a provider's scopes and permissions. Any bad entry fails
// the answer: dropping it could leave the list empty, which is no limit.
func checkScope(pid providerIdentity) error {
	if len(pid.Scopes) > maxScopes || len(pid.Permissions) > maxScopes {
		return fmt.Errorf("at most %d scopes and %d permissions", maxScopes, maxScopes)
	}
	for _, s := range pid.Scopes {
		if !scopeRE.MatchString(s) {
			return fmt.Errorf("scope %q is not <plugin>:read or <plugin>:write", s)
		}
	}
	for _, p := range pid.Permissions {
		if !naming.Permission.MatchString(p) {
			return fmt.Errorf("permission %q is not a permission name", p)
		}
	}
	return nil
}

// scopeAllows reports whether id's scopes let it call plugin with method:
// GET and HEAD need read, anything else write. need is the scope that would
// allow it.
func scopeAllows(id *identity.Identity, plugin, method string) (ok bool, need string) {
	level := scopeRead
	if method != http.MethodGet && method != http.MethodHead {
		level = scopeWrite
	}
	need = plugin + ":" + level
	if id == nil || len(id.Scopes) == 0 {
		return true, need
	}
	for _, s := range id.Scopes {
		p, l, _ := strings.Cut(s, ":")
		if (p == plugin || p == "*") && (l == scopeWrite || l == level) {
			return true, need
		}
	}
	return false, need
}

// inScope answers whether id's scopes let it call plugin with method,
// writing 403 insufficient_scope when they do not.
func inScope(w http.ResponseWriter, method string, id *identity.Identity, plugin string) bool {
	ok, need := scopeAllows(id, plugin, method)
	if !ok {
		writeError(w, http.StatusForbidden, "insufficient_scope", "this credential does not have the scope "+need)
	}
	return ok
}

// permitted reports whether id's permissions let a check of name allow:
// always without permissions, and always for plugin.access, which scopes
// govern. A permission they hold grants those it implies too.
func permitted(id identity.Identity, name string, reg permissionSet) bool {
	return len(id.Permissions) == 0 || name == pluginAccessName || slices.ContainsFunc(id.Permissions, func(p string) bool { return reg.grants(p, name) })
}

// checkName is the part of an authorize check core narrows by.
type checkName struct {
	Permission string    `json:"permission"`
	Resource   *resource `json:"resource,omitempty"`
}

// maxAuthorizeBody bounds an authorize request core reads to narrow: as much
// as permission.v1 has a provider read.
const maxAuthorizeBody = 8 << 20

// bufferedWriter keeps a response to change it before it is sent.
type bufferedWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (b *bufferedWriter) Header() http.Header         { return b.header }
func (b *bufferedWriter) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedWriter) WriteHeader(code int)        { b.code = code }

// forwardAuthorize forwards a plugin's permission.v1 authorize call and
// denies in the answer every check of a permission no one declares (a
// mistake, such as a typo, which a policy could otherwise grant by the same
// mistake) and, for a caller with permissions, every check those do not
// include, so a scoped credential never gets more from any plugin's checks
// than its permissions, whatever the provider.
func (s *server) forwardAuthorize(w http.ResponseWriter, r *http.Request, spec forwardSpec, caller string) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthorizeBody))
	if big := (*http.MaxBytesError)(nil); errors.As(err, &big) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "checks are at most 8 MB in one call")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "cannot read the request")
		return
	}
	var in struct {
		Checks []checkName `json:"checks"`
	}
	_ = json.Unmarshal(raw, &in) // a bad body is the provider's to refuse
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	reg := s.permissionSet()
	undeclared := false
	for _, c := range in.Checks {
		if !reg.declared(c.Permission) {
			undeclared = true
			s.log.Warn("a plugin checked a permission no one declares; denied", "plugin", caller, "permission", c.Permission)
			s.metrics.undeclared.WithLabelValues(caller).Inc()
		}
	}
	// The audit trail reads every answer, so it is buffered then too.
	if s.audit == nil && !undeclared && (spec.id == nil || len(spec.id.Permissions) == 0 && len(spec.id.Withheld) == 0) {
		s.forward(w, r, spec) // nothing to deny: the answer goes as it is
		return
	}

	buf := &bufferedWriter{header: http.Header{}, code: http.StatusOK}
	s.forward(buf, r, spec)
	body := buf.body.Bytes()
	if buf.code == http.StatusOK {
		// An answer core cannot narrow is not passed on: it might allow
		// what the permissions do not.
		narrowed, withheldN, ok := narrowResults(body, spec.id, in.Checks, reg)
		if !ok {
			s.log.Warn("cannot narrow a permission answer to the caller's permissions", "provider", spec.target.Name)
			writeError(w, http.StatusBadGateway, "provider_unreachable", "the permission provider gave an answer core cannot read")
			return
		}
		body = narrowed
		s.recordAnswer(r.Context(), spec.id, caller, in.Checks, body, spec.target.Name)
		if withheldN > 0 {
			s.log.Info("denied permission checks withheld from the plugin that called for the user", "plugin", caller, "subject", spec.id.Subject, "withheld", spec.id.Withheld, "checks", withheldN)
			s.metrics.withheld.WithLabelValues(caller).Add(float64(withheldN))
		}
	}
	for k, v := range buf.header {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(buf.code)
	w.Write(body)
}

// narrowResults denies, in an authorize answer, every check of a permission
// reg does not declare, every check of a permission withheld from id, and
// every check id's permissions, if any, do not include. It answers how
// many it denied as withheld.
func narrowResults(body []byte, id *identity.Identity, checks []checkName, reg permissionSet) ([]byte, int, bool) {
	var out map[string]json.RawMessage
	var results []map[string]any
	if json.Unmarshal(body, &out) != nil || json.Unmarshal(out["results"], &results) != nil || len(results) != len(checks) {
		return nil, 0, false
	}
	n := 0
	for i, c := range checks {
		if results[i] == nil {
			return nil, 0, false
		}
		switch {
		case !reg.declared(c.Permission):
			results[i]["allow"] = false
			results[i]["reason"] = "undeclared-permission"
		case id != nil && withheld(*id, c.Permission):
			results[i]["allow"] = false
			results[i]["reason"] = "withheld"
			n++
		case id != nil && !permitted(*id, c.Permission, reg):
			results[i]["allow"] = false
			results[i]["reason"] = "credential-permissions"
		}
	}
	b, err := json.Marshal(results)
	if err != nil {
		return nil, 0, false
	}
	out["results"] = b
	// Which permissions are declared decides here too, so the provider's
	// revision alone does not name what the answers were made by.
	var rev string
	if json.Unmarshal(out["revision"], &rev) == nil && rev != "" {
		out["revision"], _ = json.Marshal(rev + "." + reg.revision())
	}
	b, err = json.Marshal(out)
	return b, n, err == nil
}
