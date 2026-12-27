package store_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

func eventually(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within %v: %s", within, what)
		}
	}
}

func run(t *testing.T, d *store.DB) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestMigrate(t *testing.T) {
	raw := storetest.URL(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, latest, _ := store.Version(ctx, pool)
	var pending *store.PendingError
	if _, err := store.Migrate(ctx, pool, false); !errors.As(err, &pending) || pending.Pending != latest || !errors.Is(err, store.ErrUnavailable) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup // replicas that start together: each step runs once
	var mu sync.Mutex
	ran := 0
	for range 5 {
		wg.Go(func() {
			p, err := store.Open(ctx, raw)
			if err != nil {
				t.Error(err)
				return
			}
			defer p.Close()
			n, err := store.Migrate(ctx, p, true)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			ran += n
			mu.Unlock()
		})
	}
	wg.Wait()
	if have, _, err := store.Version(ctx, pool); have != latest || ran != latest || err != nil {
		t.Errorf("version %d of %d, %d steps ran: %v", have, latest, ran, err)
	}

	// A newer kigumi's step is fine, unless it says it is not.
	storetest.Exec(t, raw, `INSERT INTO kigumi_migrations (version, name, checksum, breaking) SELECT max(version) + 1, 'later', 'x', false FROM kigumi_migrations`)
	if n, err := store.Migrate(ctx, pool, true); n != 0 || err != nil {
		t.Error(n, err)
	}
	storetest.Exec(t, raw, `UPDATE kigumi_migrations SET breaking = true WHERE name = 'later'`)
	if _, err := store.Migrate(ctx, pool, true); err == nil || !strings.Contains(err.Error(), "newer kigumi") {
		t.Error(err)
	}
	storetest.Exec(t, raw, `DELETE FROM kigumi_migrations WHERE name = 'later'`, `UPDATE kigumi_migrations SET checksum = 'x' WHERE version = 1`)
	if _, err := store.Migrate(ctx, pool, true); err == nil || !strings.Contains(err.Error(), "is not the one") {
		t.Error(err)
	}
}

// TestManual has the store wait for kigumi db migrate, then go on by itself.
func TestManual(t *testing.T) {
	raw := storetest.URL(t)
	d, err := store.New(store.Options{URL: raw, Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	var pending *store.PendingError
	eventually(t, "it says what it waits for", 10*time.Second, func() bool { return errors.As(d.Err(), &pending) })
	if err := d.Do(func(context.Context, store.Conn) error { t.Error("used before its schema is there"); return nil }); !errors.Is(err, store.ErrUnavailable) {
		t.Error(err)
	}
	pool, err := store.Open(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := store.Migrate(context.Background(), pool, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it goes on", 10*time.Second, func() bool { return d.Err() == nil })
}

func TestURLStaysSecret(t *testing.T) {
	d, err := store.New(store.Options{URL: "postgres://someone:pw-word@127.0.0.1:1/kigumi"})
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	eventually(t, "it says why", 10*time.Second, func() bool { return strings.Contains(d.Err().Error(), "refuses the connection") })
	if s := d.Err().Error(); strings.Contains(s, "pw-word") || strings.Contains(s, "someone") {
		t.Error(s)
	}
	if _, err := store.New(store.Options{URL: "postgres://someone:pw-word@[/x"}); err == nil || strings.Contains(err.Error(), "pw-word") {
		t.Error(err)
	}
}

func join(t *testing.T, raw, name string) (*store.DB, *store.Replicas, ed25519.PublicKey, context.CancelFunc) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(nil)
	d := storetest.New(t, raw)
	c := store.Join(d, store.Replica{Name: name, Version: "1.0.0", KeyID: "key-" + name, PublicKey: pub}, func() string { return "hash" })
	storetest.Run(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return d, c, pub, stop
}

func TestReplicas(t *testing.T) {
	raw := storetest.URL(t)
	_, a, pubA, stopA := join(t, raw, "a")
	if k := a.Key("key-b"); k != nil {
		t.Error("a key of nobody")
	}
	_, b, pubB, _ := join(t, raw, "b")
	// Known at once, though a asked for it a moment before it was there.
	if !a.Key("key-b").Equal(pubB) || !b.Key("key-a").Equal(pubA) || len(a.Keys()) != 2 {
		t.Error("a replica does not know the other's key")
	}
	l, err := b.List()
	if err != nil || len(l) != 2 || l[0].Name != "a" || !l[0].Alive || l[0].ConfigHash != "hash" || l[0].ID != a.ID() {
		t.Fatal(l, err)
	}

	// One that stops leaves the list, and what it signed is good a while.
	stopA()
	if l, _ := b.List(); len(l) != 1 || l[0].Name != "b" {
		t.Error(l)
	}
	if _, ok := b.Keys()["key-a"]; !ok {
		t.Error("the key went with its replica")
	}
	storetest.Exec(t, raw, `UPDATE replicas SET seen = now() - interval '61 minutes' WHERE name = 'a'`, `UPDATE replicas SET seen = now() - interval '1 minute' WHERE name = 'b'`)
	if _, ok := b.Keys()["key-a"]; ok {
		t.Error("the key of a replica long gone is still good")
	}
	if l, _ := b.List(); len(l) != 1 || l[0].Alive {
		t.Error("one not seen for a while counts as running", l)
	}
	// A row that went missing comes back.
	storetest.Exec(t, raw, `DELETE FROM replicas`)
	eventually(t, "b joins again", store.SeenEvery+2*time.Second, func() bool { _, ok := b.Keys()["key-b"]; return ok })
}

// TestReplicasFirst: the oldest that runs is the first, and each hears when
// all have one config again.
func TestReplicasFirst(t *testing.T) {
	raw := storetest.URL(t)
	hashes := [2]string{"old", "old"}
	settled := [2]int{}
	var rs [2]*store.Replicas
	look := func() {
		t.Helper()
		for range 2 { // the second time, each sees what the other said
			for _, r := range rs {
				if err := r.Look(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for i := range rs {
		d := storetest.New(t, raw)
		rs[i] = store.Join(d, store.Replica{Name: string(rune('a' + i)), KeyID: string(rune('a' + i)), PublicKey: make(ed25519.PublicKey, ed25519.PublicKeySize)}, func() string { return hashes[i] })
		rs[i].OnSettled(func() { settled[i]++ })
		storetest.Run(t, d)
	}
	look()
	if !rs[0].First() || rs[1].First() || settled != [2]int{} {
		t.Errorf("first %v, %v; settled %v", rs[0].First(), rs[1].First(), settled)
	}
	hashes[0] = "new"
	look()
	if settled != [2]int{} {
		t.Errorf("settled while they differ: %v", settled)
	}
	hashes[1] = "new"
	look()
	if settled != [2]int{1, 1} {
		t.Errorf("settled %v, want once each", settled)
	}
	storetest.Exec(t, raw, `UPDATE replicas SET stopped = now() WHERE name = 'a'`)
	if err := rs[1].Look(); err != nil || !rs[1].First() {
		t.Error("the one left is not the first", err)
	}
}

func TestNotes(t *testing.T) {
	raw := storetest.URL(t)
	a, b := storetest.New(t, raw), storetest.New(t, raw)
	var mu sync.Mutex
	var heard []string
	b.OnNote("x", func(v string) { mu.Lock(); heard = append(heard, v); mu.Unlock() })
	has := func(v string) bool { mu.Lock(); defer mu.Unlock(); return slices.Contains(heard, v) }
	storetest.Run(t, a)
	storetest.Run(t, b)
	note := func(v string) error {
		return a.Do(func(ctx context.Context, q store.Conn) error { return store.Note(ctx, q, "x", v) })
	}
	eventually(t, "it listens", 5*time.Second, func() bool { _ = note("one:two"); return has("one:two") })

	// The server drops every connection: the store is back by itself, and
	// says that notes were missed.
	mu.Lock()
	heard = nil
	mu.Unlock()
	storetest.Exec(t, raw, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND query LIKE '%_notes%'`)
	eventually(t, "it says that notes were missed", 10*time.Second, func() bool { return has("") })
	eventually(t, "it hears again", 10*time.Second, func() bool { _ = note("three"); return has("three") })
}
