package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/core"
	"kigumi.sadman.xyz/kigumi/internal/session"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// TestDBCore moves what core knows of people from its file to PostgreSQL and
// back, and through an export.
func TestDBCore(t *testing.T) {
	plain, admin, prefix := storetest.Database(t)
	m := newMoving(t, "")
	path := m.file("kigumi", "sessions.json")
	if out := m.do(0, "status", "kigumi"); !strings.Contains(out, "File") || !strings.Contains(out, "empty") {
		t.Error(out)
	}
	s, err := session.Open(path, session.Policy{IdleTimeout: time.Hour, MaxAge: time.Hour, MaxPerUser: 5})
	if err != nil {
		t.Fatal(err)
	}
	alice := session.Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev"}}
	token, _, err := s.Create("basic", alice, "", time.Time{}, time.Time{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.SeenUser("basic", alice, time.Now())
	s.SetPreferences(alice.Subject, "Asia/Tokyo", "dark")
	want := func(file bool) {
		t.Helper()
		cfg, err := loadConfig(m.conf)
		if err != nil {
			t.Fatal(err)
		}
		us, _, err := readPeople(context.Background(), cfg, file)
		if err != nil || len(us) != 1 || us[0].Identity.Subject != alice.Subject || us[0].Theme != "dark" || us[0].Timezone != "Asia/Tokyo" || us[0].Provider != "basic" {
			b, _ := json.Marshal(us)
			t.Errorf("%s %v", b, err)
		}
	}
	zip := filepath.Join(m.dir, "x.zip")
	if out := m.do(0, "export", "-o", zip, "kigumi"); !strings.Contains(out, "exported") {
		t.Error(out)
	}

	// The same kigumi.yml, now with a database.
	b, _ := os.ReadFile(m.conf)
	os.WriteFile(filepath.Join(m.dir, "admin"), []byte(admin), 0o600)
	os.WriteFile(m.conf, []byte(strings.Replace(string(b), "plugins:\n", fmt.Sprintf("database: {url: %q, keyFile: key, adminUrlFile: admin, rolePrefix: %s}\nplugins:\n", plain, prefix), 1)), 0o600)
	if out := m.do(1, "status", "kigumi"); !strings.Contains(out, "kigumi db setup") {
		t.Error(out)
	}
	if out := m.do(0, "setup"); !strings.Contains(out, "kigumi") {
		t.Error(out)
	}
	m.do(0, "status", "kigumi")
	if out := m.do(0, "migrate", "kigumi"); !strings.Contains(out, "current") {
		t.Error(out)
	}
	m.do(0, "check", "kigumi")
	if out := m.do(0, "copy", "kigumi"); !strings.Contains(out, "copied") {
		t.Error(out)
	}
	want(false)
	storetest.Exec(t, strings.TrimSpace(admin), `SET ROLE `+prefix+`kigumi`, `DO $$ BEGIN IF NOT EXISTS (SELECT FROM `+prefix+`kigumi.sessions WHERE hash = '`+session.Hash(token)+`') THEN RAISE 'the copy signs people out'; END IF; END $$`)
	if out := m.do(1, "import", zip, "kigumi"); !strings.Contains(out, "--replace") {
		t.Error(out)
	}
	m.do(0, "import", zip, "kigumi", "--replace")
	want(false)

	// While a replica runs, its records stay as they are.
	storetest.Exec(t, admin, `SET ROLE `+prefix+`kigumi`, `INSERT INTO `+prefix+`kigumi.replicas (id, name, version, config_hash, key_id, public_key) VALUES ('x', 'x', '', '', '', '')`)
	if out := m.do(1, "import", zip, "kigumi", "--replace"); !strings.Contains(out, "stop every replica") {
		t.Error(out)
	}
	storetest.Exec(t, admin, `SET ROLE `+prefix+`kigumi`, `DELETE FROM `+prefix+`kigumi.replicas`)

	unlock, err := core.LockDataDir(filepath.Join(m.dir, "data"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if out := m.do(1, "copy", "--to", "sqlite", "--replace", "kigumi"); !strings.Contains(out, "kigumi is running") {
		t.Error(out)
	}
	unlock()
	if out := m.do(1, "copy", "--to", "sqlite", "kigumi"); !strings.Contains(out, "--replace") {
		t.Error(out)
	}
	m.do(0, "copy", "--to", "sqlite", "--replace", "kigumi")
	want(true)
}
