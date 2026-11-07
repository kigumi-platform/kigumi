// Command echo is a minimal kigumi plugin used as a test fixture.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
)

const (
	authPath        = "/_kigumi/cap/auth.v1/authenticate"
	catalogUserPath = "/_kigumi/cap/catalog.v1/entities/user/"
	permissionPath  = "/_kigumi/cap/permission.v1/authorize"
	uiPath          = "/_kigumi/cap/ui.v1/"
)

type server struct {
	name, token, manifest string
	failHealth            bool
	// auth.v1 provider mode, on when authSub is set or authGuest is true:
	// answers {"identity": {"sub": authSub, ...}}, or {"guest": true} with
	// authGuest. With authCookie or authBearer set it answers only requests
	// whose forwarded headers carry that cookie name or that bearer token,
	// and {"identity": null} to the rest.
	authSub      string
	authGroups   []string
	authGuest    bool
	authCookie   string
	authBearer   string
	catalogUsers map[string]json.RawMessage // "namespace/name" -> User entity; nil disables the lookup
	// permission.v1 provider mode, on when permission is set: allows every check
	// except plugin.access for the plugins in permDeny; permFail answers 500;
	// permLog, when set, gets one line per authorize call (the checked plugin
	// names, comma-separated).
	permission bool
	permDeny   map[string]bool
	permFail   bool
	permLog    string
	ui         bool // ui.v1 provider mode: serves kit.css
	// relay mode, on when ECHO_RELAY=1: a request whose path contains
	// /relay/ is replayed as GET {KIGUMI_CORE}/<rest> with the plugin token,
	// and core's answer is passed back unchanged.
	relay bool
	core  string

	mu         sync.Mutex
	config     any
	configured bool
	lastAuth   json.RawMessage // last auth.v1 request body; nil until the first call
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "echo:", err)
		os.Exit(1)
	}
}

func run() error {
	s := &server{
		name:       os.Getenv("KIGUMI_PLUGIN_NAME"),
		token:      os.Getenv("KIGUMI_TOKEN"),
		manifest:   os.Getenv("ECHO_MANIFEST"),
		failHealth: os.Getenv("ECHO_FAIL_HEALTH") == "1",
		config:     map[string]any{},
		authSub:    os.Getenv("ECHO_AUTH_SUB"),
		authGuest:  os.Getenv("ECHO_AUTH_GUEST") == "1",
		authCookie: os.Getenv("ECHO_AUTH_COOKIE"),
		authBearer: os.Getenv("ECHO_AUTH_BEARER"),
	}
	if g := os.Getenv("ECHO_AUTH_GROUPS"); g != "" {
		s.authGroups = strings.Split(g, ",")
	}
	if raw := os.Getenv("ECHO_CATALOG_USERS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &s.catalogUsers); err != nil {
			return fmt.Errorf("parse ECHO_CATALOG_USERS: %w", err)
		}
	}
	if deny, ok := os.LookupEnv("ECHO_PERMISSION_DENY"); ok {
		s.permission, s.permDeny = true, map[string]bool{}
		for _, n := range strings.Split(deny, ",") {
			if n != "" {
				s.permDeny[n] = true
			}
		}
	}
	if os.Getenv("ECHO_PERMISSION_FAIL") == "1" {
		s.permission, s.permFail = true, true
	}
	s.permLog = os.Getenv("ECHO_PERMISSION_LOG")
	s.ui = os.Getenv("ECHO_UI") == "1"
	s.relay, s.core = os.Getenv("ECHO_RELAY") == "1", os.Getenv("KIGUMI_CORE")
	if s.manifest == "" {
		s.manifest = fmt.Sprintf("apiVersion: kigumi/v1\nname: %s\nversion: 0.0.0\n", s.name)
	}
	if raw := os.Getenv("KIGUMI_CONFIG"); raw != "" {
		var cfg any
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return fmt.Errorf("parse KIGUMI_CONFIG: %w", err)
		}
		s.config = cfg
	}

	network, addr := "unix", strings.TrimPrefix(os.Getenv("KIGUMI_LISTEN"), "unix:")
	if a := os.Getenv("ECHO_ADDR"); a != "" {
		network, addr = "tcp", a
	}
	ln, err := net.Listen(network, addr)
	if err != nil {
		return err
	}

	srv := &http.Server{Handler: s}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)
	go func() {
		<-sig
		fmt.Println("echo: shutting down")
		srv.Shutdown(context.Background())
	}()
	fmt.Println("echo: listening")
	if err := srv.Serve(ln); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *server) authorized(r *http.Request) bool {
	return s.token == "" || r.Header.Get("Authorization") == "Bearer "+s.token
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if ref, ok := strings.CutPrefix(r.URL.Path, catalogUserPath); ok && s.catalogUsers != nil {
		s.catalogUser(w, r, ref)
		return
	}
	if r.URL.Path == permissionPath && s.permission {
		s.authorize(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, uiPath) && s.ui {
		s.uiAsset(w, r)
		return
	}
	if _, rest, ok := strings.Cut(r.URL.Path, "/relay/"); ok && s.relay {
		s.relayCall(w, r, "/"+rest)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && strings.HasSuffix(r.URL.Path, "/openapi.json") {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, apiDocument)
		return
	}
	switch r.URL.Path {
	case "/_kigumi/test/exit":
		os.Exit(1)
	case "/_kigumi/manifest", "/_kigumi/health", "/_kigumi/config", authPath:
		if (r.URL.Path != authPath || s.authMode()) && !s.authorized(r) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
			return
		}
	}
	switch r.URL.Path {
	case authPath:
		if !s.authMode() {
			s.catchAll(w, r)
			return
		}
		s.authenticate(w, r)
	case "/_kigumi/manifest":
		w.Header().Set("Content-Type", "application/yaml")
		io.WriteString(w, s.manifest)
	case "/_kigumi/health":
		s.mu.Lock()
		ok := s.configured && !s.failHealth
		s.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case "/_kigumi/config":
		var cfg any
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
		s.mu.Lock()
		s.config, s.configured = cfg, true
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		s.catchAll(w, r)
	}
}

func (s *server) authMode() bool { return s.authSub != "" || s.authGuest }

// authenticate answers an auth.v1 authenticate call.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.mu.Lock()
	s.lastAuth = body
	s.mu.Unlock()
	var in struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	recognised := s.authCookie == "" && s.authBearer == ""
	if s.authCookie != "" {
		h := http.Header{"Cookie": in.Headers["Cookie"]}
		if _, err := (&http.Request{Header: h}).Cookie(s.authCookie); err == nil {
			recognised = true
		}
	}
	if s.authBearer != "" && slices.Contains(in.Headers["Authorization"], "Bearer "+s.authBearer) {
		recognised = true
	}
	var out map[string]any
	switch {
	case !recognised:
		out = map[string]any{"identity": nil}
	case s.authGuest:
		out = map[string]any{"guest": true}
	default:
		id := map[string]any{"sub": s.authSub}
		if len(s.authGroups) > 0 {
			id["groups"] = s.authGroups
		}
		out = map[string]any{"identity": id}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// uiAsset answers a ui.v1 file request. kit.css carries a JSON dump of the
// request headers plus headers core must not pass on to the browser.
func (s *server) uiAsset(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.URL.Path != uiPath+"kit.css" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css")
	w.Header().Set("ETag", `"e1"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Set-Cookie", "leak=1")
	w.Header().Set("X-Secret", "1")
	if r.Header.Get("If-None-Match") == `"e1"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	json.NewEncoder(w).Encode(r.Header)
}

// relayCall calls core at path as this plugin and copies the answer back.
func (s *server) relayCall(w http.ResponseWriter, r *http.Request, path string) {
	u := strings.TrimRight(s.core, "/") + path
	if r.URL.RawQuery != "" {
		u += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

// authorize answers a permission.v1 authorize call.
func (s *server) authorize(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	if r.Header.Get("X-Kigumi-Identity") == "" {
		writeError(w, http.StatusBadRequest, "identity_required", "identity required")
		return
	}
	var in struct {
		Checks []struct {
			Permission string `json:"permission"`
			Resource   struct{ Type, Ref string }
		} `json:"checks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.permLog != "" {
		var names []string
		for _, c := range in.Checks {
			names = append(names, c.Resource.Ref)
		}
		if f, err := os.OpenFile(s.permLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, strings.Join(names, ","))
			f.Close()
		}
	}
	if s.permFail {
		writeError(w, http.StatusInternalServerError, "failing", "permission provider failing")
		return
	}
	type result struct {
		Allow  bool   `json:"allow"`
		Reason string `json:"reason"`
	}
	results := make([]result, len(in.Checks))
	for i, c := range in.Checks {
		results[i] = result{Allow: true, Reason: "echo-allow"}
		if c.Permission == "plugin.access" && c.Resource.Type == "plugin" && s.permDeny[c.Resource.Ref] {
			results[i] = result{Reason: "echo-deny"}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"results": results})
}

// catalogUser answers a catalog.v1 user lookup from the configured entities.
func (s *server) catalogUser(w http.ResponseWriter, r *http.Request, ref string) {
	if !s.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid plugin token")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	entity, ok := s.catalogUsers[ref]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"entity_not_found","message":"not found"}}`)
		return
	}
	w.Write(entity)
}

// apiDocument documents the catch-all under /api<mount>: any single-segment
// path and method answers the echo.
const apiDocument = `{"openapi":"3.1.0","info":{"title":"echo","version":"1"},
"paths":{"/{path}":{"parameters":[{"name":"path","in":"path","required":true,"schema":{"type":"string"}}],
"get":{"responses":{"200":{"description":"The echo.","content":{"application/json":{"schema":{"type":"object"}}}}}},
"post":{"responses":{"200":{"description":"The echo.","content":{"application/json":{"schema":{"type":"object"}}}}}}}},
"components":{"schemas":{"Error":{"type":"object","required":["error"],"properties":{"error":{"type":"object","required":["code","message"],"properties":{"code":{"type":"string"},"message":{"type":"string"}}}}}}}}`

func (s *server) catchAll(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cfg, last := s.config, s.lastAuth
	s.mu.Unlock()
	echo := map[string]any{
		"plugin":          s.name,
		"method":          r.Method,
		"path":            r.URL.Path,
		"query":           r.URL.RawQuery,
		"headers":         r.Header,
		"config":          cfg,
		"lastAuthRequest": last,
		"dataDir":         os.Getenv("KIGUMI_DATA_DIR"),
		"env":             os.Environ(),
	}
	if r.URL.Path == "/_kigumi/cap/catalog-source.v1/documents" {
		// A catalog source with nothing in it, as catalog-source.v1 says.
		echo["items"], echo["problems"] = []any{}, []any{}
	}
	writeJSON(w, http.StatusOK, echo)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// writeError answers in kigumi's error shape.
func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}
