// Package storetest gives tests core's store in a real PostgreSQL.
package storetest

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"kigumi.sadman.xyz/kigumi/internal/store"
)

// EnvURL names the PostgreSQL server, of 15 or later, tests make schemas in.
const EnvURL = "KIGUMI_TEST_POSTGRES_URL"

// URL makes an empty schema and answers its URL. The test is skipped without
// a server.
func URL(t *testing.T) string {
	t.Helper()
	raw := os.Getenv(EnvURL)
	if raw == "" {
		t.Skip(EnvURL + " is not set")
	}
	schema := "kg_test_" + strings.ToLower(rand.Text()[:12])
	Exec(t, raw, `CREATE SCHEMA `+schema)
	t.Cleanup(func() { Exec(t, raw, `DROP SCHEMA `+schema+` CASCADE`) })
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// Exec runs statements at raw.
func Exec(t *testing.T, raw string, sql ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	for _, q := range sql {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// New is a store at raw that is not running yet.
func New(t *testing.T, raw string) *store.DB {
	t.Helper()
	d, err := store.New(store.Options{URL: raw})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Run runs d until the test ends, and waits until it can be used.
func Run(t *testing.T, d *store.DB) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-d.Ready():
	case <-time.After(20 * time.Second):
		t.Fatalf("the store is not ready: %v", d.Err())
	}
}

// Database makes an empty database with an admin of only the rights the docs
// ask for, and answers its URL without a user, that of the admin, and a
// prefix for roles which are removed with it.
func Database(t *testing.T) (plain, admin, prefix string) {
	t.Helper()
	raw := os.Getenv(EnvURL)
	if raw == "" {
		t.Skip(EnvURL + " is not set")
	}
	id := strings.ToLower(rand.Text()[:12])
	name, adm := "kgt_"+id, "kgta_"+id
	prefix = "kgtr_" + id + "_"
	Exec(t, raw, `CREATE ROLE `+adm+` LOGIN CREATEROLE PASSWORD 'adm'`, `CREATE DATABASE `+name, `GRANT CREATE ON DATABASE `+name+` TO `+adm)
	t.Cleanup(func() {
		Exec(t, raw, `DROP DATABASE `+name+` WITH (FORCE)`, `DO $$ DECLARE r text; BEGIN
			FOR r IN SELECT rolname FROM pg_roles WHERE starts_with(rolname, '`+prefix+`') ORDER BY rolcanlogin DESC LOOP EXECUTE format('DROP ROLE %I', r); END LOOP;
			DROP ROLE `+adm+`; END $$`)
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	u.User = url.UserPassword(adm, "adm")
	admin = u.String()
	u.User = nil
	return u.String(), admin, prefix
}
