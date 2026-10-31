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
	"strings"
	"sync"
	"syscall"
)

type server struct {
	name, token, manifest string
	failHealth            bool

	mu         sync.Mutex
	config     any
	configured bool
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
	}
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
	switch r.URL.Path {
	case "/_kigumi/test/exit":
		os.Exit(1)
	case "/_kigumi/manifest", "/_kigumi/health", "/_kigumi/config":
		if !s.authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	switch r.URL.Path {
	case "/_kigumi/manifest":
		w.Header().Set("Content-Type", "application/yaml")
		io.WriteString(w, s.manifest)
	case "/_kigumi/health":
		s.mu.Lock()
		ok := s.configured && !s.failHealth
		s.mu.Unlock()
		if !ok {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	case "/_kigumi/config":
		var cfg any
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.config, s.configured = cfg, true
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		s.mu.Lock()
		cfg := s.config
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"plugin":  s.name,
			"method":  r.Method,
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"headers": r.Header,
			"config":  cfg,
		})
	}
}
