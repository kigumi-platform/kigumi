package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
	"kigumi.sadman.xyz/kigumi/internal/testplugin"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// replica is a core that shares its database with others, and runs a
// program of its own as plugin one.
type replica struct {
	*Core
	dir, bin string
	mu       sync.Mutex
	extra    string       // of its kigumi.yml, after plugin one's run
	loads    atomic.Int32 // how often it read it again
	loading  func()       // when set, called as it does
}

func (r *replica) set(extra string) { r.mu.Lock(); defer r.mu.Unlock(); r.extra = extra }

func replicas(t *testing.T, o store.CommandOptions, names ...string) (rs []*replica, plain string) {
	t.Helper()
	return replicasChecking(t, 0, o, names...)
}

// replicasChecking is replicas that check their plugins' health every so
// often, 0 for the usual. After registry.LivenessMisses checks they restart
// one that hangs.
func replicasChecking(t *testing.T, every time.Duration, o store.CommandOptions, names ...string) (rs []*replica, plain string) {
	t.Helper()
	plain, admin, prefix := storetest.Database(t)
	guest := strings.TrimPrefix(guestPlugins(t), "plugins:\n")
	echo, err := os.ReadFile(testplugin.Build(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		r := &replica{dir: t.TempDir()}
		r.bin = filepath.Join(r.dir, "one")
		for f, s := range map[string]string{"key": strings.Repeat("k", 40), "admin": admin} {
			os.WriteFile(filepath.Join(r.dir, f), []byte(s), 0o600)
		}
		os.WriteFile(r.bin, echo, 0o755)
		body := func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			return fmt.Sprintf("audit: {instance: %s}\ndatabase: {url: %q, keyFile: key, adminUrlFile: admin, rolePrefix: %s}\nplugins:\n%s  - name: one\n    run: %s\n%s", name, plain, prefix, guest, r.bin, r.extra)
		}
		r.Core = newCore(t, parseConfig(t, r.dir, body()))
		r.commandOptions, r.readyTimeout = o, 3*time.Second
		if every > 0 {
			r.monitorInterval = every
		}
		echoEnv(r.Core, map[string]string{"one": manifestYAML("one", nil, nil, "")})
		r.SetLoader(func() (*config.Config, error) {
			r.loads.Add(1)
			if r.loading != nil {
				r.loading()
			}
			return config.Parse([]byte("apiVersion: kigumi/v1\n"+body()), r.dir, func(string) (string, bool) { return "", false })
		})
		if err := r.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		eventually(t, "one is ready", func() bool { return r.reg.Status("one") == registry.StatusReady })
		rs = append(rs, r)
	}
	// Which goes first depends on what the others last shared.
	for _, r := range rs {
		r.replicas.Touch()
	}
	for _, r := range rs {
		eventually(t, "each hears that the others are ready", func() bool {
			var every server.EveryReplica
			down, up := r.byPlugin("one", r.otherReplicas(&every), &every)
			return len(down) == 0 && len(up) == len(rs)-1
		})
	}
	return rs, plain
}

func (r *replica) pid() int { return r.pluginPIDs()["one"] }

// breakPlugin has plugin one not come back from its next restart.
func (r *replica) breakPlugin() {
	os.Remove(r.bin)
	os.WriteFile(r.bin, []byte("#!/bin/sh\nexit 1\n"), 0o755)
}

// neverBothDown fails t if plugin one is ever down on every replica at once,
// until the function it answers is called.
func neverBothDown(t *testing.T, rs []*replica) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	downs := make([]int, len(rs))
	go func() {
		defer close(done)
		for {
			down := 0
			for i, r := range rs {
				if r.reg.Status("one") != registry.StatusReady {
					down++
					downs[i]++
				}
			}
			if down == len(rs) {
				t.Error("no replica had the plugin")
				return
			}
			select {
			case <-quit:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(quit)
		<-done
		if !t.Failed() && slices.Contains(downs, 0) {
			t.Errorf("a restart was not seen: %v", downs)
		}
	})
}

func states(rs []server.ReplicaResult) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name+" "+r.State)
	}
	return strings.Join(out, ", ")
}

// auditOf is the events of typ in r's own trail.
func auditOf(t *testing.T, r *replica, typ string) (out []specaudit.Event) {
	t.Helper()
	filepath.WalkDir(r.conf().Audit.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for l := range strings.Lines(string(b)) {
			var e specaudit.Event
			if json.Unmarshal([]byte(l), &e) == nil && e.Type == typ {
				out = append(out, e)
			}
		}
		return nil
	})
	return out
}

const alice = "user:default/alice"

func TestReloadEveryReplica(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{}, "a", "b")
	a, b := rs[0], rs[1]
	pa, pb := a.pid(), b.pid()
	stop := neverBothDown(t, rs)
	defer stop()
	for _, r := range rs {
		r.set("    config: {x: 1}\n")
	}
	res, err := a.ReloadEveryReplica(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if states(res.Replicas) != "a done, b done" || !res.Replicas[0].Self || res.Replicas[1].Self || !slices.Equal(res.Restarted, []string{"one"}) || !slices.Equal(res.Replicas[1].Restarted, []string{"one"}) {
		t.Errorf("%+v", res)
	}
	if a.pid() == pa || b.pid() == pb || a.loads.Load() != 1 || b.loads.Load() != 1 {
		t.Errorf("loads %d and %d", a.loads.Load(), b.loads.Load())
	}
	got := auditOf(t, b, "core.config.reload")
	if len(got) != 1 || got[0].Data["askedBy"] != alice || got[0].Data["askedOn"] != "a" || got[0].Actor.Type != "system" || got[0].CorrelationID != res.Command || got[0].Outcome != "success" {
		t.Errorf("%+v", got)
	}

	// The other one's file is bad: it goes on, and its answer has no value.
	pb = b.pid()
	a.set("    config: {x: 2}\n")
	b.set("    config: {x: hunter2}\n    nope: hunter2\n")
	res, err = a.ReloadEveryReplica(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if states(res.Replicas) != "a done, b rejected" || len(res.Replicas[1].Problems) == 0 || b.pid() != pb || b.reg.Status("one") != registry.StatusReady {
		t.Errorf("%+v", res.Replicas)
	}
	if got := auditOf(t, b, "core.config.reload"); len(got) != 2 || got[1].Outcome != "failure" || got[1].Reason != "invalid_config" {
		t.Errorf("%+v", got)
	}

	// This one's is: nothing changes on any.
	loads := a.loads.Load()
	_, err = b.ReloadEveryReplica(context.Background(), alice)
	var bad *server.RejectedConfig
	if !errors.As(err, &bad) || states(bad.Replicas) != "b rejected, a skipped" || a.loads.Load() != loads {
		t.Errorf("%v %+v", err, bad)
	}
}

func TestRestartEveryReplica(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{}, "a", "b")
	a, b := rs[0], rs[1]
	pa, pb := a.pid(), b.pid()
	stop := neverBothDown(t, rs)
	defer stop()
	// Two at once, on different replicas: one after the other, or refused as
	// the same.
	var wg sync.WaitGroup
	var restarted, refused atomic.Int32
	for _, r := range rs {
		wg.Go(func() {
			every, err := r.restartEveryReplica(context.Background(), "one", alice, false)
			var busy *server.BusyError
			switch {
			case errors.As(err, &busy):
				refused.Add(1)
			case err != nil || strings.Count(states(every.Replicas), "done") != 2:
				t.Errorf("%+v %v", every, err)
			default:
				restarted.Add(1)
			}
		})
		wg.Go(func() {
			if res, err := r.ReloadEveryReplica(context.Background(), alice); err != nil || strings.Count(states(res.Replicas), "done") != 2 {
				t.Errorf("%+v %v", res, err)
			}
		})
	}
	wg.Wait()
	stop()
	if restarted.Load() == 0 || restarted.Load()+refused.Load() != 2 || a.pid() == pa || b.pid() == pb || a.loads.Load() != 2 || b.loads.Load() != 2 {
		t.Errorf("restarted %d, refused %d, loads %d and %d", restarted.Load(), refused.Load(), a.loads.Load(), b.loads.Load())
	}
	for _, d := range b.reg.Details() {
		if d.Name == "one" && d.Restarts != int(restarted.Load()) {
			t.Errorf("%d restarts", d.Restarts)
		}
	}

	// A plugin that does not come back stays down on one replica only.
	pb = b.pid()
	a.breakPlugin()
	every, err := a.restartEveryReplica(context.Background(), "one", alice, false)
	if err != nil || states(every.Replicas) != "a failed, b skipped" || b.pid() != pb || !strings.Contains(every.Replicas[1].Message, "because of a: plugin one is not ready") {
		t.Errorf("%+v %v", every, err)
	}
	if _, err := a.restartEveryReplica(context.Background(), "nobody", alice, false); !errors.Is(err, server.ErrNotManaged) {
		t.Error(err)
	}
}

// A restart begins where the plugin is not ready, so it is never down on
// every replica, and can leave the others as they are.
func TestRestartNotReadyFirst(t *testing.T) {
	// Checking less often leaves time to restart what hangs before b does.
	rs, _ := replicasChecking(t, 400*time.Millisecond, store.CommandOptions{}, "a", "b")
	a, b := rs[0], rs[1]
	restart := func(r *replica, only bool, want string) {
		t.Helper()
		every, err := r.restartEveryReplica(context.Background(), "one", alice, only)
		if err != nil || states(every.Replicas) != want {
			t.Errorf("%+v %v, want %s", every.Replicas, err, want)
		}
	}
	// hang has the plugin of b answer no health check, until it restarts.
	hears := func(notReady int) {
		t.Helper()
		eventually(t, "a hears how b's is", func() bool {
			b.replicas.Touch()
			var every server.EveryReplica
			down, _ := a.byPlugin("one", a.otherReplicas(&every), &every)
			return len(down) == notReady
		})
	}
	hang := func() {
		t.Helper()
		pid := 0
		// To pause process 0 is to pause this test and its make, for good.
		eventually(t, "b's plugin runs", func() bool { pid = b.pid(); return pid > 0 })
		syscall.Kill(pid, syscall.SIGSTOP)
		hears(1)
	}
	hears(0)
	if _, err := a.restartEveryReplica(context.Background(), "one", alice, true); !errors.Is(err, server.ErrAllReady) {
		t.Errorf("all ready: %v", err)
	}
	hang()
	pa, pb := a.pid(), b.pid()
	restart(a, true, "b done")
	if a.pid() != pa || b.pid() == pb {
		t.Error("a was restarted, or b was not")
	}
	hang()
	restart(a, false, "b done, a done")
	hang()
	restart(b, true, "b done")

	// One that stays down leaves the ready one alone.
	b.breakPlugin()
	hang()
	pa = a.pid()
	restart(a, false, "b failed, a skipped")
	if a.pid() != pa {
		t.Error("the only ready one was restarted")
	}
}

// Replicas work without notes, as behind a connection pooler.
func TestEveryReplicaPolling(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{Deaf: true, Poll: 200 * time.Millisecond}, "a", "b")
	every, err := rs[1].restartEveryReplica(context.Background(), "one", alice, false)
	if err != nil || states(every.Replicas) != "b done, a done" {
		t.Errorf("%+v %v", every, err)
	}
}

// Replicas that died or hang are named, and the rest have their turn.
func TestEveryReplicaNotAnswering(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{TakeWithin: time.Second, DoWithin: 2 * time.Second}, "a", "b", "c")
	a, b, c := rs[0], rs[1], rs[2]
	exec := func(sql string) {
		t.Helper()
		if err := a.store.Do(func(ctx context.Context, q store.Conn) error { _, err := q.Exec(ctx, sql); return err }); err != nil {
			t.Fatal(err)
		}
	}
	// Killed a moment ago: it still counts as running.
	exec(`INSERT INTO replicas (id, name, version, config_hash, key_id, public_key, started) VALUES ('ghost', 'ghost', '', '', '', '', now() - interval '1 hour')`)
	start := time.Now()
	res, err := a.ReloadEveryReplica(context.Background(), alice)
	if err != nil || states(res.Replicas) != "a done, ghost timeout, b done, c done" || time.Since(start) > 8*time.Second {
		t.Errorf("%+v %v after %v", res, err, time.Since(start))
	}
	exec(`UPDATE replicas SET stopped = now() WHERE id = 'ghost'`)

	// One hangs as it does it. Nobody knows its state, so the next is not
	// touched.
	release := make(chan struct{})
	b.loading = func() { <-release }
	loads := c.loads.Load()
	res, err = a.ReloadEveryReplica(context.Background(), alice)
	if err != nil || states(res.Replicas) != "a done, b timeout, c skipped" || c.loads.Load() != loads {
		t.Errorf("%+v %v", res, err)
	}
	close(release)
	eventually(t, "b takes commands again", func() bool {
		res, err := c.ReloadEveryReplica(context.Background(), alice)
		return err == nil && states(res.Replicas) == "c done, a done, b done"
	})

	// One stops: the others do not wait for it.
	if err := b.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if res, err = a.ReloadEveryReplica(context.Background(), alice); err != nil || states(res.Replicas) != "a done, c done" {
		t.Errorf("%+v %v", res, err)
	}
}

// While the database is away each replica does its own part, and says that
// it is alone.
func TestEveryReplicaWithoutDatabase(t *testing.T) {
	rs, plain := replicas(t, store.CommandOptions{}, "a", "b")
	a, b := rs[0], rs[1]
	u, _ := url.Parse(plain)
	name := strings.TrimPrefix(u.Path, "/")
	storetest.Exec(t, os.Getenv(storetest.EnvURL), `ALTER DATABASE `+name+` ALLOW_CONNECTIONS false`,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '`+name+`'`)
	a.set("    title: One\n")
	res, err := a.ReloadEveryReplica(context.Background(), alice)
	if err != nil || !slices.Equal(res.Updated, []string{"one"}) || len(res.Replicas) != 0 || res.ReplicasError == "" || b.loads.Load() != 0 {
		t.Errorf("%+v %v", res, err)
	}
	pid := a.pid()
	every, err := a.restartEveryReplica(context.Background(), "one", alice, false)
	if err != nil || every.ReplicasError == "" || len(every.Replicas) != 0 {
		t.Errorf("%+v %v", every, err)
	}
	eventually(t, "it restarts", func() bool { return a.pid() != pid && a.pid() != 0 })

	storetest.Exec(t, os.Getenv(storetest.EnvURL), `ALTER DATABASE `+name+` ALLOW_CONNECTIONS true`)
	eventually(t, "the database is back", func() bool { return a.store.Err() == nil && b.store.Err() == nil })
	if res, err = a.ReloadEveryReplica(context.Background(), alice); err != nil || states(res.Replicas) != "a done, b done" || b.loads.Load() != 1 {
		t.Errorf("%+v %v, b read its file %d times", res, err, b.loads.Load())
	}
}

// Someone who may not reaches no replica.
func TestEveryReplicaRefused(t *testing.T) {
	rs, _ := replicas(t, store.CommandOptions{}, "a", "b")
	for _, path := range []string{"/_kigumi/config/reload", "/_kigumi/plugins/one/restart"} {
		rec := httptest.NewRecorder()
		rs[0].Handler().ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if rec.Code != 401 {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	asked := -1
	if err := rs[0].store.Do(func(ctx context.Context, q store.Conn) error {
		return q.QueryRow(ctx, `SELECT count(*) FROM commands`).Scan(&asked)
	}); err != nil || asked != 0 || rs[0].loads.Load()+rs[1].loads.Load() != 0 {
		t.Errorf("%d commands: %v", asked, err)
	}
}

// Without a database the answer is as with one core.
func TestReloadWithoutReplicas(t *testing.T) {
	c, _ := liveCore(t, guestPlugins(t), nil)
	res, err := c.ReloadEveryReplica(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); string(b) != `{"added":[],"removed":[],"restarted":[],"updated":[],"needsRestart":[],"warnings":[]}` {
		t.Error(string(b))
	}
}
