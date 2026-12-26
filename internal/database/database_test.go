package database

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

func access(t *testing.T, raw, prefix, key string) *Access {
	t.Helper()
	f := filepath.Join(t.TempDir(), "key")
	os.WriteFile(f, []byte(key+"\n"), 0o600)
	a, err := New(raw, prefix, f)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var key1, key2 = strings.Repeat("a", 40), strings.Repeat("b", 40)

func TestNames(t *testing.T) {
	a := access(t, "postgres://db.example.com/kigumi", "kigumi_", key1)
	if r := a.Role("auth-token"); r != "kigumi_auth_token" {
		t.Error(r)
	}
	long := a.Role(strings.Repeat("x", 80))
	if len(a.login(strings.Repeat("x", 80))) > 63 || long == a.Role(strings.Repeat("x", 81)) {
		t.Error(long)
	}
	u, _ := url.Parse(a.URL("auth-token"))
	if u.Query().Get("sslmode") != "verify-full" {
		t.Error("a remote server's certificate is not checked")
	}
	if a.URL("a") != access(t, "postgres://db.example.com/kigumi", "kigumi_", key1).URL("a") {
		t.Error("another replica makes another login")
	}
	pw := func(a *Access, p string) string { u, _ := url.Parse(a.URL(p)); s, _ := u.User.Password(); return s }
	b := access(t, "postgres://db.example.com/kigumi", "kigumi_", key2)
	if pw(a, "a") == pw(a, "b") || pw(a, "a") == pw(b, "a") || a.KeyID() == b.KeyID() {
		t.Error("passwords or key ids are shared")
	}
}

func TestURLs(t *testing.T) {
	for raw, ok := range map[string]bool{
		"postgres://db/kigumi": true, "postgresql://db:5432/kigumi?sslmode=require": true, "postgres:///kigumi?host=/run/postgresql": true,
		"mysql://db/kigumi": false, "postgres://u:p@db/kigumi": false, "postgres://db": false, "postgres:///kigumi": false, "db": false,
	} {
		if (CheckURL(raw) == "") != ok {
			t.Errorf("%s: %q", raw, CheckURL(raw))
		}
	}
	for raw, want := range map[string]bool{
		"postgres://db/k": false, "postgres://db/k?sslmode=require": true, "postgres://db/k?sslmode=disable": true,
		"postgres://127.0.0.1/k?sslmode=disable": false, "postgres://localhost/k": false,
	} {
		if Unverified(raw) != want {
			t.Errorf("%s: Unverified is %v", raw, !want)
		}
	}
	f := filepath.Join(t.TempDir(), "key")
	os.WriteFile(f, []byte("short"), 0o600)
	if _, err := New("postgres://db/k", "", f); err == nil || strings.Contains(err.Error(), "short\"") {
		t.Error(err)
	}
}

// TestSetup needs a PostgreSQL whose user may make roles and databases.
func TestSetup(t *testing.T) {
	admin := os.Getenv("KIGUMI_TEST_POSTGRES_URL")
	if admin == "" {
		t.Skip("KIGUMI_TEST_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	root, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close(ctx)
	exec := func(q string) {
		t.Helper()
		if _, err := root.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// an admin with only what the docs ask for, not a superuser
	const db, adm = "kigumi_setup_test", "kigumi_setup_admin"
	clean := func() {
		root.Exec(ctx, `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`)
		rows, _ := root.Query(ctx, `SELECT rolname FROM pg_roles WHERE rolname LIKE 'kst\_%' OR rolname = '`+adm+`' ORDER BY rolcanlogin DESC, rolname`)
		names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, n := range names {
			root.Exec(ctx, `DROP OWNED BY `+n)
			root.Exec(ctx, `DROP ROLE `+n)
		}
	}
	clean()
	t.Cleanup(clean)
	exec(`CREATE ROLE ` + adm + ` LOGIN CREATEROLE PASSWORD 'adm'`)
	exec(`CREATE DATABASE ` + db)
	exec(`GRANT CREATE ON DATABASE ` + db + ` TO ` + adm)
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	plain := *u
	plain.User = nil
	u.User = url.UserPassword(adm, "adm")
	plugins := []string{"auth-token", "catalog"}
	a := access(t, plain.String(), "kst_", key1)

	if ch, err := a.Setup(ctx, u.String(), plugins, SetupOptions{DryRun: true}); err != nil || len(ch) != 2 || len(ch[0].Created) != 3 {
		t.Fatalf("%+v %v", ch, err)
	}
	if _, err := pgx.Connect(ctx, a.URL("catalog")); err == nil {
		t.Fatal("a dry run made a login")
	}
	// replicas that start together
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { _, err := a.Setup(ctx, u.String(), plugins, SetupOptions{}); errs <- err })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ch, _ := a.Setup(ctx, u.String(), plugins, SetupOptions{}); len(ch) != 2 || len(ch[0].Created) != 0 {
		t.Errorf("a second setup changed something: %+v", ch)
	}

	sign := func(a *Access, p string) *pgx.Conn {
		t.Helper()
		c, err := pgx.Connect(ctx, a.URL(p))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(ctx) })
		return c
	}
	tok, cat := sign(a, "auth-token"), sign(a, "catalog")
	if _, err := tok.Exec(ctx, `CREATE TABLE tokens (id TEXT); INSERT INTO tokens VALUES ('t')`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SELECT * FROM kst_auth_token.tokens`, `CREATE TABLE kst_auth_token.x (a TEXT)`, `SET ROLE kst_auth_token`, `CREATE TABLE public.x (a TEXT)`, `CREATE ROLE kst_more`} {
		if _, err := cat.Exec(ctx, q); err == nil {
			t.Errorf("another plugin may run %s", q)
		}
	}

	// a new key: new logins, the old ones and the records stay
	b := access(t, plain.String(), "kst_", key2)
	if _, err := b.Setup(ctx, u.String(), plugins, SetupOptions{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sign(b, "auth-token").QueryRow(ctx, `SELECT count(*) FROM tokens`).Scan(&n); err != nil || n != 1 {
		t.Error(n, err)
	}
	sign(a, "auth-token")
	ch, err := b.Setup(ctx, u.String(), plugins, SetupOptions{RemoveOldLogins: true})
	if err != nil || len(ch[0].Removed) != 1 {
		t.Fatalf("%+v %v", ch, err)
	}
	if _, err := pgx.Connect(ctx, a.URL("auth-token")); err == nil {
		t.Error("the old login still works")
	}
	sign(b, "auth-token")

	exec(`REVOKE CREATE ON DATABASE ` + db + ` FROM ` + adm)
	if _, err := b.Setup(ctx, u.String(), []string{"scm"}, SetupOptions{}); err == nil || !strings.Contains(err.Error(), "CREATE on the database") {
		t.Error(err)
	}
}
