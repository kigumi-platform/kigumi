package server

import (
	"bytes"
	"encoding/json"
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

// inScope answers whether id's scopes let it call plugin with r's method,
// writing 403 insufficient_scope when they do not.
func inScope(w http.ResponseWriter, r *http.Request, id *identity.Identity, plugin string) bool {
	ok, need := scopeAllows(id, plugin, r.Method)
	if !ok {
		writeError(w, http.StatusForbidden, "insufficient_scope", "this credential does not have the scope "+need)
	}
	return ok
}

// permitted reports whether id's permissions let a check of name allow:
// always without permissions, and always for plugin.access, which scopes
// govern.
func permitted(id identity.Identity, name string) bool {
	return len(id.Permissions) == 0 || name == pluginAccessName || slices.Contains(id.Permissions, name)
}

// checkName is the part of an authorize check core narrows by.
type checkName struct {
	Permission string `json:"permission"`
}

// maxAuthorizeBody bounds an authorize request core reads to narrow.
const maxAuthorizeBody = 4 << 20

// bufferedWriter keeps a response to change it before it is sent.
type bufferedWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (b *bufferedWriter) Header() http.Header         { return b.header }
func (b *bufferedWriter) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedWriter) WriteHeader(code int)        { b.code = code }

// forwardAuthorize forwards a plugin's permission.v1 authorize call for a
// caller with permissions, and denies every check those do not include, so
// a scoped credential never gets more from any plugin's checks than its
// permissions, whatever the provider.
func (s *server) forwardAuthorize(w http.ResponseWriter, r *http.Request, spec forwardSpec) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAuthorizeBody))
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

	buf := &bufferedWriter{header: http.Header{}, code: http.StatusOK}
	s.forward(buf, r, spec)
	body := buf.body.Bytes()
	if buf.code == http.StatusOK {
		// An answer core cannot narrow is not passed on: it might allow
		// what the permissions do not.
		narrowed, ok := narrowResults(body, *spec.id, in.Checks)
		if !ok {
			s.log.Warn("cannot narrow a permission answer to the caller's permissions", "provider", spec.target.Name)
			writeError(w, http.StatusBadGateway, "provider_unreachable", "the permission provider gave an answer core cannot read")
			return
		}
		body = narrowed
	}
	for k, v := range buf.header {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(buf.code)
	w.Write(body)
}

// narrowResults denies, in an authorize answer, every check id's
// permissions do not include.
func narrowResults(body []byte, id identity.Identity, checks []checkName) ([]byte, bool) {
	var out map[string]json.RawMessage
	var results []map[string]any
	if json.Unmarshal(body, &out) != nil || json.Unmarshal(out["results"], &results) != nil || len(results) != len(checks) {
		return nil, false
	}
	for i, c := range checks {
		if results[i] == nil {
			return nil, false
		}
		if !permitted(id, c.Permission) {
			results[i]["allow"] = false
			results[i]["reason"] = "credential-permissions"
		}
	}
	b, err := json.Marshal(results)
	if err != nil {
		return nil, false
	}
	out["results"] = b
	b, err = json.Marshal(out)
	return b, err == nil
}
