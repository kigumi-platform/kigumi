package database

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func accessTo(t *testing.T, raw string) *Access {
	t.Helper()
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte(strings.Repeat("k", MinKey)), 0o600)
	a, err := New(raw, "kigumi_", key)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// The admin's password never travels to another machine unencrypted because
// its URL forgot to say so.
func TestAdminTLS(t *testing.T) {
	for _, c := range []struct {
		url, admin string
		tls        bool
		checked    bool
	}{
		{"postgres://db.example.com/kigumi", "postgres://admin:x@db.example.com/kigumi", true, true},
		{"postgres://db.example.com/kigumi?sslmode=disable", "postgres://admin:x@db.example.com/kigumi", false, false},
		{"postgres://db.example.com/kigumi?sslmode=disable", "postgres://admin:x@db.example.com/kigumi?sslmode=verify-full", true, true},
		{"postgres://db.example.com/kigumi", "postgres://admin:x@db.example.com/kigumi?sslmode=disable", false, false},
		{"postgres://127.0.0.1/kigumi", "postgres://admin:x@db.example.com/kigumi", true, true},
		{"postgres://127.0.0.1/kigumi", "postgres://admin:x@/kigumi?host=db.example.com", true, true},
	} {
		cfg, err := accessTo(t, c.url).admin(c.admin)
		if err != nil {
			t.Errorf("%s: %v", c.admin, err)
			continue
		}
		if (cfg.TLSConfig != nil) != c.tls || c.checked && (cfg.TLSConfig.ServerName != "db.example.com" || len(cfg.Fallbacks) != 0) {
			t.Errorf("%s with %s: TLS %+v, fallbacks %d", c.admin, c.url, cfg.TLSConfig, len(cfg.Fallbacks))
		}
	}
	for _, bad := range []string{"host=db.example.com user=admin", "db.example.com", "mysql://db/x"} {
		if _, err := accessTo(t, "postgres://127.0.0.1/kigumi").admin(bad); err == nil || strings.Contains(err.Error(), "example") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// Why a connection failed is told, and neither user nor password.
func TestReason(t *testing.T) {
	serve := func(answer string, then func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					io.ReadFull(c, make([]byte, 8)) // SSLRequest
					io.WriteString(c, answer)
					if then != nil {
						then(c)
					}
				}()
			}
		}()
		return l.Addr().String()
	}
	web := httptest.NewTLSServer(nil)
	defer web.Close()
	self := &tls.Config{Certificates: web.TLS.Certificates}
	closed := httptest.NewServer(nil)
	closed.Close()
	for addr, want := range map[string]string{
		serve("N", nil): "doesn't use TLS",
		serve("S", func(c net.Conn) { tls.Server(c, self).Handshake() }): "isn't trusted",
		closed.Listener.Addr().String():                                  "refuses the connection",
		"no-such-host.invalid:5432":                                      "name can't be found",
	} {
		_, err := accessTo(t, "postgres://"+addr+"/kigumi?sslmode=verify-full").Setup(context.Background(), "postgres://admin:hunter2@"+addr+"/kigumi", []string{"catalog"}, SetupOptions{})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v, want %q", addr, err, want)
		}
	}
}
