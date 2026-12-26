package store_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// commander is a replica that takes commands with do, nil for one that takes
// none.
func commander(t *testing.T, raw, name string, o store.CommandOptions, do func(context.Context, store.Command) any) (*store.Commands, *store.Replicas) {
	t.Helper()
	d := storetest.New(t, raw)
	replicas := store.Join(d, store.Replica{Name: name, KeyID: "key-" + name, PublicKey: ed25519.PublicKey{1}}, func() string { return "" })
	c := store.NewCommands(d, replicas, o)
	storetest.Run(t, d)
	if do != nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx, do) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	return c, replicas
}

func begin(t *testing.T, c *store.Commands) *store.Turn {
	t.Helper()
	turn, err := c.Begin(store.CommandRestart, "docs", "user:default/alice")
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func TestCommands(t *testing.T) {
	for name, deaf := range map[string]bool{"notes": false, "polling only": true} {
		t.Run(name, func(t *testing.T) {
			raw := storetest.URL(t)
			o := store.CommandOptions{Poll: 200 * time.Millisecond, Deaf: deaf}
			if !deaf {
				o.Poll = 5 * time.Second // so only a note is this quick
			}
			var ran atomic.Int32
			var got store.Command
			a, _ := commander(t, raw, "a", o, nil)
			_, b := commander(t, raw, "b", o, func(_ context.Context, c store.Command) any { got = c; ran.Add(1); return map[string]int{"n": 7} })
			time.Sleep(300 * time.Millisecond) // it listens
			turn := begin(t, a)
			start := time.Now()
			for range 2 { // asked again, it is the same command
				raw, err := turn.Ask(context.Background(), b.ID())
				var v struct{ N int }
				if json.Unmarshal(raw, &v); err != nil || v.N != 7 {
					t.Fatal(string(raw), err)
				}
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("took %v", d)
			}
			time.Sleep(500 * time.Millisecond)
			if want := (store.Command{ID: turn.ID, Kind: store.CommandRestart, Plugin: "docs", AskedBy: "user:default/alice", AskedOn: "a"}); ran.Load() != 1 || got != want {
				t.Errorf("ran %d times: %+v", ran.Load(), got)
			}
		})
	}
}

// Of replicas that begin at once one has the turn, and the next once it ends
// or its replica is gone.
func TestCommandTurns(t *testing.T) {
	raw := storetest.URL(t)
	o := store.CommandOptions{Poll: 50 * time.Millisecond}
	a, _ := commander(t, raw, "a", o, nil)
	b, _ := commander(t, raw, "b", o, nil)
	var wg sync.WaitGroup
	var turns, busy atomic.Int32
	var won atomic.Pointer[store.Turn]
	for i := range 10 {
		wg.Go(func() {
			turn, err := []*store.Commands{a, b}[i%2].Begin(store.CommandReload, "", "x")
			var be *store.BusyError
			switch {
			case err == nil:
				turns.Add(1)
				won.Store(turn)
			case errors.As(err, &be) && be.Command.Kind == store.CommandReload:
				busy.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if turns.Load() != 1 || busy.Load() != 9 {
		t.Fatalf("%d turns, %d busy", turns.Load(), busy.Load())
	}
	won.Load().End()
	lost := begin(t, a)
	storetest.Exec(t, raw, `UPDATE commands SET expires = now() - interval '1 second' WHERE finished IS NULL`)
	begin(t, b).End()
	if _, err := lost.Ask(context.Background(), "any"); !errors.Is(err, store.ErrTurnLost) {
		t.Error(err)
	}
}

// A replica that does not do a command in time never does it later, nor what
// was asked of the one before it.
func TestCommandsNotDone(t *testing.T) {
	raw := storetest.URL(t)
	o := store.CommandOptions{Poll: 50 * time.Millisecond, TakeWithin: 500 * time.Millisecond, DoWithin: time.Second}
	a, _ := commander(t, raw, "a", o, nil)
	turn := begin(t, a)
	_, silent := commander(t, raw, "silent", o, nil)
	if _, err := turn.Ask(context.Background(), silent.ID()); !errors.Is(err, store.ErrNotTaken) {
		t.Error(err)
	}
	storetest.Exec(t, raw, `DO $$ BEGIN IF EXISTS (SELECT FROM command_replicas WHERE state <> 'dropped') THEN RAISE 'it may still be taken'; END IF; END $$`)
	storetest.Exec(t, raw, `UPDATE replicas SET stopped = now() WHERE name = 'silent'`)
	start := time.Now()
	turn.End()
	turn = begin(t, a)
	if _, err := turn.Ask(context.Background(), silent.ID()); !errors.Is(err, store.ErrGone) || time.Since(start) > o.TakeWithin {
		t.Error(err, time.Since(start))
	}

	release := make(chan struct{})
	var ran atomic.Int32
	_, slow := commander(t, raw, "slow", o, func(context.Context, store.Command) any { ran.Add(1); <-release; return 1 })
	if _, err := turn.Ask(context.Background(), slow.ID()); !errors.Is(err, store.ErrNoAnswer) {
		t.Error(err)
	}
	close(release)
	turn.End()
	if raw, err := begin(t, a).Ask(context.Background(), slow.ID()); err != nil || string(raw) != "1" || ran.Load() != 2 {
		t.Error(string(raw), err, ran.Load())
	}

	// One that expired, and one for another start of the same replica.
	storetest.Exec(t, raw, `DELETE FROM commands`,
		`INSERT INTO commands (id, kind, plugin, asked_by, asked_on, expires) VALUES ('old', 'reload', '', '', '', now() - interval '1 second'), ('new', 'reload', '', '', '', now() + interval '1 minute')`,
		`INSERT INTO command_replicas (command, replica, state) VALUES ('old', '`+slow.ID()+`', 'asked'), ('new', 'before-it', 'asked')`)
	time.Sleep(300 * time.Millisecond)
	if ran.Load() != 2 {
		t.Error("it did what was not for it")
	}
	// An expired one does not hide one that is not.
	storetest.Exec(t, raw, `INSERT INTO command_replicas (command, replica, state) VALUES ('new', '`+slow.ID()+`', 'asked')`)
	eventually(t, "it does the other", 3*time.Second, func() bool { return ran.Load() == 3 })
	// Old ones leave, with what each replica did.
	storetest.Exec(t, raw, `UPDATE commands SET created = now() - interval '25 hours'`)
	commander(t, raw, "next", o, func(context.Context, store.Command) any { return nil })
	eventually(t, "old commands are gone", 3*time.Second, func() bool {
		return emptyTable(t, raw, "command_replicas")
	})
}

func emptyTable(t *testing.T, raw, table string) bool {
	t.Helper()
	pool, err := store.Open(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var some bool
	if err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT FROM `+table+`)`).Scan(&some); err != nil {
		t.Fatal(err)
	}
	return !some
}

// After the database was away longer than a replica may be silent, the others
// still count as running.
func TestOthersAfterOutage(t *testing.T) {
	raw := storetest.URL(t)
	_, a, _, _ := join(t, raw, "a")
	join(t, raw, "b")
	storetest.Exec(t, raw, `UPDATE replicas SET seen = now() - interval '1 minute'`,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND query LIKE '%_notes%'`)
	if l, err := a.Others(); err != nil || len(l) != 1 || l[0].Name != "b" {
		t.Error(l, err)
	}
}
