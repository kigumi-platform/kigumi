package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// logOf is a replica's way to the log: it can be away, and hear no notes.
type logOf struct {
	*store.DB
	away atomic.Bool
	deaf bool
}

func (l *logOf) AppendEvents(r []string) (string, int64, error) {
	if l.away.Load() {
		return "", 0, store.ErrUnavailable
	}
	return l.DB.AppendEvents(r)
}

func (l *logOf) ReadEvents(epoch string, after int64, limit int) (store.EventPage, error) {
	if l.away.Load() {
		return store.EventPage{}, store.ErrUnavailable
	}
	return l.DB.ReadEvents(epoch, after, limit)
}

func (l *logOf) OnNote(topic string, f func(string)) {
	if !l.deaf {
		l.DB.OnNote(topic, f)
	}
}

// replicaHub is the hub of a replica of core on the database raw. more changes
// it before it runs.
func replicaHub(t *testing.T, raw string, opts EventsOptions, more ...func(*logOf)) (*EventHub, *logOf) {
	t.Helper()
	d := storetest.New(t, raw)
	storetest.Run(t, d)
	l := &logOf{DB: d}
	for _, f := range more {
		f(l)
	}
	e := NewEventHub(opts)
	e.Share(l, slog.New(slog.DiscardHandler))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	within(t, "the window is there", func() bool { _, _, err := e.h.list(&watcher{}, 0); return err == nil || l.away.Load() })
	return e, l
}

func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not within 10 seconds: " + what)
		}
	}
}

func testEvents(ids ...string) []*hubEvent {
	var out []*hubEvent
	for _, id := range ids {
		out = append(out, &hubEvent{ev: cloudEvent{SpecVersion: "1.0", ID: id, Source: "pub", Type: "pub.job.done.v1", Data: []byte(`{"n":1}`)}, to: []string{"user:default/alice"}, browser: true})
	}
	return out
}

func subscriber() *watcher {
	return &watcher{caller: "plugin:sub", kind: watcherPlugin, types: []string{"pub.*"}, data: true}
}

func heard(t *testing.T, w *watcher) *hubEvent {
	t.Helper()
	select {
	case e := <-w.ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("nothing heard")
		return nil
	}
}

// Every replica hands out all events, whoever published them, in one order;
// notes or not.
func TestSharedEventOrder(t *testing.T) {
	raw := storetest.URL(t)
	var hubs []*EventHub
	for i := range 3 {
		h, _ := replicaHub(t, raw, EventsOptions{}, func(l *logOf) { l.deaf = i == 2 })
		hubs = append(hubs, h)
	}
	const each, by = 20, 4
	var ws []*watcher
	for _, h := range hubs {
		w := subscriber()
		if _, err := h.h.watchHead(w); err != nil {
			t.Fatal(err)
		}
		ws = append(ws, w)
	}
	var all sync.WaitGroup
	for i, h := range hubs {
		for j := range by {
			all.Go(func() {
				for n := range each / 2 {
					evs := testEvents(fmt.Sprint(i, j, n, "a"), fmt.Sprint(i, j, n, "b"))
					if err := h.h.publish(evs); err != nil {
						t.Error(err)
					}
					// Whoever published sees it at once.
					if got, _, _ := h.h.list(&watcher{}, 1000); !slices.ContainsFunc(got, func(e *hubEvent) bool {
						return e.ev.ID == evs[1].ev.ID && e.ev.ResourceVersion == evs[1].ev.ResourceVersion
					}) {
						t.Error("published, and not in the window")
					}
				}
			})
		}
	}
	all.Wait()
	var first []string
	for i, w := range ws {
		var got []string
		last := uint64(0)
		for range len(hubs) * by * each {
			e := heard(t, w)
			if last != 0 && e.rv != last+1 {
				t.Fatalf("replica %d: %d after %d", i, e.rv, last)
			}
			last = e.rv
			got = append(got, e.ev.ID)
			if string(e.ev.Data) != `{"n":1}` || !e.browser || len(e.to) != 1 {
				t.Fatalf("%+v", e)
			}
		}
		if first == nil {
			first = got
		} else if !slices.Equal(first, got) {
			t.Errorf("replica %d has another order", i)
		}
	}
}

// A watcher goes on at another replica where it was, also at one that started
// later or has not heard of its version yet.
func TestSharedEventResume(t *testing.T) {
	raw := storetest.URL(t)
	a, _ := replicaHub(t, raw, EventsOptions{})
	evs := testEvents("1", "2", "3")
	if err := a.h.publish(evs); err != nil {
		t.Fatal(err)
	}
	b, _ := replicaHub(t, raw, EventsOptions{}, func(l *logOf) { l.deaf = true })
	backlog, err := b.h.watchFrom(subscriber(), evs[0].ev.ResourceVersion)
	if err != nil || len(backlog) != 2 || backlog[0].ev.ID != "2" {
		t.Fatal(backlog, err)
	}
	for i := range 20 { // each new to b
		next := testEvents(fmt.Sprint("n", i))
		if err := a.h.publish(next); err != nil {
			t.Fatal(err)
		}
		w := subscriber()
		if backlog, err := b.h.watchFrom(w, next[0].ev.ResourceVersion); err != nil || len(backlog) != 0 {
			t.Fatal(backlog, err)
		}
		b.h.unwatch(w)
	}
	for _, v := range []string{"other.1", evs[0].ev.ResourceVersion + "000"} {
		if _, err := b.h.watchFrom(subscriber(), v); !errors.Is(err, errGone) {
			t.Errorf("%s: %v", v, err)
		}
	}
}

// Past the window, a version is gone at every replica. A replica that missed
// events ends its watchers rather than skip some.
func TestSharedEventWindow(t *testing.T) {
	raw := storetest.URL(t)
	a, la := replicaHub(t, raw, EventsOptions{MaxEvents: 5})
	b, lb := replicaHub(t, raw, EventsOptions{MaxEvents: 5})
	one := testEvents("0")
	if err := a.h.publish(one); err != nil {
		t.Fatal(err)
	}
	w := subscriber()
	if _, err := b.h.watchFrom(w, one[0].ev.ResourceVersion); err != nil {
		t.Fatal(err)
	}
	lb.away.Store(true)
	for i := range 4 {
		if err := a.h.publish(testEvents(fmt.Sprint(i, "a"), fmt.Sprint(i, "b"), fmt.Sprint(i, "c"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := la.TrimEvents(time.Hour, 5); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, raw, `DO $$ BEGIN IF (SELECT count(*) FROM event_log) <> 5 THEN RAISE 'not trimmed'; END IF; END $$`)
	lb.away.Store(false)
	select {
	case <-w.over:
	case <-time.After(10 * time.Second):
		t.Fatal("it missed events, and goes on")
	}
	for _, h := range []*EventHub{a, b} {
		within(t, "the window moves", func() bool {
			_, err := h.h.watchFrom(subscriber(), one[0].ev.ResourceVersion)
			return errors.Is(err, errGone)
		})
		if got, _, err := h.h.list(&watcher{}, 100); err != nil || len(got) != 5 || got[0].ev.ID != "3c" {
			t.Errorf("%d %v", len(got), err)
		}
	}
	if err := la.TrimEvents(0, 5); err != nil { // all are too old
		t.Fatal(err)
	}
	within(t, "old events go", func() bool { got, _, _ := b.h.list(&watcher{}, 100); return len(got) == 0 })
	if err := b.h.publish(testEvents("after")); err != nil {
		t.Error(err)
	}
}

// After the server lost the unlogged tables, or a backup was restored,
// every replica starts a new epoch, so nobody goes on from a wrong place.
func TestSharedEventEpoch(t *testing.T) {
	for what, sql := range map[string]string{
		"crash":    `TRUNCATE event_log, event_head`,
		"restored": `UPDATE event_head SET home = 1, head = 2`,
	} {
		t.Run(what, func(t *testing.T) {
			raw := storetest.URL(t)
			a, _ := replicaHub(t, raw, EventsOptions{})
			b, _ := replicaHub(t, raw, EventsOptions{})
			evs := testEvents("1", "2", "3")
			if err := a.h.publish(evs); err != nil {
				t.Fatal(err)
			}
			w := subscriber()
			if _, err := b.h.watchFrom(w, evs[2].ev.ResourceVersion); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, raw, sql)
			select {
			case <-w.over:
			case <-time.After(10 * time.Second):
				t.Fatal("goes on in an epoch that is gone")
			}
			if _, err := b.h.watchFrom(subscriber(), evs[2].ev.ResourceVersion); !errors.Is(err, errGone) {
				t.Error(err)
			}
			next := testEvents("4")
			if err := a.h.publish(next); err != nil {
				t.Fatal(err)
			}
			if _, err := b.h.watchFrom(subscriber(), next[0].ev.ResourceVersion); err != nil {
				t.Error(err)
			}
			ea, _ := a.h.position()
			if eb, _ := b.h.position(); ea != eb {
				t.Errorf("two epochs: %s and %s", ea, eb)
			}
		})
	}
}

// While the database is away, publishing is 503, open streams stay, and
// core's own events come after.
func TestSharedEventsAway(t *testing.T) {
	raw := storetest.URL(t)
	hub, l := replicaHub(t, raw, EventsOptions{})
	e := eventsSetup(t, EventsOptions{}, func(o *Options) { o.Events = hub })
	w := &watcher{caller: "x", kind: watcherAdmin}
	from, err := hub.h.watchHead(w)
	if err != nil {
		t.Fatal(err)
	}
	pub, sub := map[string]string{"Authorization": "Bearer tok-pub"}, map[string]string{"Authorization": "Bearer tok-sub"}
	body := `{"events":[{"type":"pub.job.done.v1"}]}`
	l.away.Store(true)
	if rec := doBody(e, "POST", eventsPath, body, pub); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("publish: %d %s", rec.Code, rec.Body)
	}
	hub.PublishCore(PluginStatusChanged, "plugin:a", map[string]string{"plugin": "a", "from": "ready", "to": "unhealthy"})
	if rec := do(e.h, "GET", eventsPath+"?limit=0", sub); rec.Code != http.StatusOK {
		t.Errorf("list: %d %s", rec.Code, rec.Body)
	}
	if _, err := hub.h.watchFrom(subscriber(), from); err != nil {
		t.Errorf("a version it has: %v", err)
	}
	if rec := do(e.h, "GET", eventsPath+"?watch=true&resourceVersion="+from+"9", sub); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a version it can't look up: %d", rec.Code)
	}
	l.away.Store(false)
	if ev := heard(t, w); ev.ev.Type != PluginStatusChanged {
		t.Errorf("%+v", ev.ev)
	}
	if rec := doBody(e, "POST", eventsPath, body, pub); rec.Code != http.StatusAccepted {
		t.Errorf("publish: %d %s", rec.Code, rec.Body)
	}

	none, _ := replicaHub(t, raw, EventsOptions{}, func(l *logOf) { l.away.Store(true) })
	e = eventsSetup(t, EventsOptions{}, func(o *Options) { o.Events = none })
	for _, q := range []string{"?limit=0", "?watch=true"} {
		if rec := do(e.h, "GET", eventsPath+q, sub); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s before the window is there: %d", q, rec.Code)
		}
	}
}

// A bookmark never passes an event that still waits for its watcher.
func TestBookmarkWaits(t *testing.T) {
	h := newHub(EventsOptions{}, nil)
	w := subscriber()
	if _, err := h.watchHead(w); err != nil {
		t.Fatal(err)
	}
	if err := h.publish(testEvents("1")); err != nil {
		t.Fatal(err)
	}
	if v, ok := h.bookmark(w); ok {
		t.Error("passes an event: ", v)
	}
	<-w.ch
	if v, ok := h.bookmark(w); !ok || v != h.version(1) {
		t.Error(v, ok)
	}
}

// A watcher whose stream ends hears nothing after what it missed: a later
// version would have it come back from there, and never know.
func TestEndedWatcherHearsNoMore(t *testing.T) {
	for name, end := range map[string]func(*hub, *watcher){
		"too far behind": func(h *hub, _ *watcher) {
			var ids []string
			for i := range watchBuffer + 1 {
				ids = append(ids, strconv.Itoa(i))
			}
			h.publish(testEvents(ids...))
		},
		"another window": func(h *hub, _ *watcher) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.restart(h.epoch, h.head+5)
			h.loaded = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(EventsOptions{}, nil)
			w := subscriber()
			if _, err := h.watchHead(w); err != nil {
				t.Fatal(err)
			}
			end(h, w)
			waiting := len(w.ch)
			for range waiting {
				<-w.ch
			}
			if err := h.publish(testEvents("later")); err != nil {
				t.Fatal(err)
			}
			if n := len(w.ch); n > 0 {
				t.Errorf("hears version %d after a gap", (<-w.ch).rv)
			}
			if v, ok := h.bookmark(w); ok {
				t.Error("a bookmark passes the gap: ", v)
			}
			select {
			case <-w.over:
			default:
				t.Error("its stream goes on")
			}
		})
	}
}
