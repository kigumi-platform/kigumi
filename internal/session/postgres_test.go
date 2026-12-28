package session

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// replicas are two replicas of core on one database.
type replicas struct {
	t      *testing.T
	url    string
	a, b   *Postgres
	la, lb *PostgresLogins
	ended  *endings
}

type endings struct {
	mu sync.Mutex
	by map[string]int // id/why
}

func (e *endings) add(x Session, why string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.by[x.ID+"/"+why]++
}

func (e *endings) count(id, why string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.by[id+"/"+why]
}

func twoReplicas(t *testing.T, file string) *replicas {
	c := &replicas{t: t, url: storetest.URL(t), ended: &endings{by: map[string]int{}}}
	p := policy
	p.Ended = c.ended.add
	da, db := storetest.New(t, c.url), storetest.New(t, c.url)
	c.a, c.b = NewPostgres(da, p, file), NewPostgres(db, p, file)
	c.la, c.lb = NewPostgresLogins(da), NewPostgresLogins(db)
	storetest.Run(t, da)
	storetest.Run(t, db)
	return c
}

// listen waits until both replicas hear notes: one sent before that is lost.
func (c *replicas) listen() {
	c.t.Helper()
	heard := func(s *Postgres, d string) bool {
		s.sessions.mu.Lock()
		defer s.sessions.mu.Unlock()
		return s.sessions.forgot[d] > 0
	}
	eventually(c.t, "both replicas hear notes", 20*time.Second, func() bool {
		d := digest(rand.Text())
		if err := c.a.db.Do(func(ctx context.Context, q store.Conn) error { return store.Note(ctx, q, sessionsTopic, d) }); err != nil {
			c.t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		return heard(c.a, d) && heard(c.b, d)
	})
}

// pass lets d go by: every time the database keeps moves back.
func (c *replicas) pass(d time.Duration) {
	c.t.Helper()
	by := fmt.Sprintf("- interval '%d milliseconds'", d.Milliseconds())
	storetest.Exec(c.t, c.url,
		`UPDATE sessions SET created = created `+by+`, auth_time = auth_time `+by+`, last_seen = last_seen `+by+`, expires = expires `+by+`, checked = checked `+by+`, checking_until = checking_until `+by,
		`UPDATE people SET seen = seen `+by+`, checked = checked `+by+`, looking_until = looking_until `+by,
		`UPDATE logins SET expires = expires `+by)
	for _, s := range []*Postgres{c.a, c.b} {
		s.sessions.mu.Lock()
		s.sessions.by, s.sessions.gen = nil, s.sessions.gen+1
		s.sessions.mu.Unlock()
		s.people.mu.Lock()
		s.people.by, s.people.gen = nil, s.people.gen+1
		s.people.mu.Unlock()
	}
}

func eventually(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within %v: %s", within, what)
		}
	}
}

func signIn(t *testing.T, s Store, id Identity, replaces string) (string, *Session) {
	t.Helper()
	tok, x, err := s.Create("basic", id, "ext-1", time.Time{}, time.Time{}, "10.0.0.1", "curl", replaces)
	if err != nil {
		t.Fatal(err)
	}
	return tok, x
}

func alive(t *testing.T, s Store, tok string) bool {
	t.Helper()
	_, ok, err := s.Lookup(tok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestPostgresSessions(t *testing.T) {
	c := twoReplicas(t, "")
	tok, x := signIn(t, c.a, alice(), "")
	if got := x.Expires.Sub(x.Created); got < 24*time.Hour-time.Second || got > 24*time.Hour+time.Second {
		t.Errorf("lasts %v", got)
	}
	got, ok, err := c.b.Lookup(tok)
	if err != nil || !ok || got.ID != x.ID || got.ExternalID != "ext-1" || got.IP != "10.0.0.1" || !slices.Equal(got.Identity.Groups, alice().Groups) {
		t.Fatalf("the other replica has %+v %v %v", got, ok, err)
	}
	if n, err := c.b.Active(); n != 1 || err != nil {
		t.Error(n, err)
	}
	if x, ok, err := c.b.Get(x.ID); !ok || err != nil || x.Provider != "basic" {
		t.Error(x, ok, err)
	}
	if l, err := c.b.List(alice().Subject); len(l) != 1 || err != nil {
		t.Error(l, err)
	}

	// Signed out at one replica, it ends at the other at once: well before
	// that would read it again.
	if !alive(t, c.a, tok) || !alive(t, c.b, tok) {
		t.Fatal("not signed in")
	}
	if o, err := c.a.Delete(tok); err != nil || o == nil || o.ID != x.ID {
		t.Fatal(o, err)
	}
	if alive(t, c.a, tok) {
		t.Error("signed in after signing out")
	}
	eventually(t, "signed out at the other replica", rememberFor/2, func() bool { return !alive(t, c.b, tok) })

	// A sign-in replaces the browser's older session, and MaxPerUser (2)
	// ends the oldest, whichever replicas they were made at.
	first, fx := signIn(t, c.a, alice(), "")
	second, _ := signIn(t, c.b, alice(), "")
	replaced, _ := signIn(t, c.a, alice(), second)
	last, _ := signIn(t, c.b, alice(), "")
	for tok, want := range map[string]bool{first: false, second: false, replaced: true, last: true} {
		eventually(t, "sessions over the limit end", rememberFor/2, func() bool { return alive(t, c.a, tok) == want && alive(t, c.b, tok) == want })
	}
	if c.ended.count(fx.ID, EndLimit) != 1 {
		t.Error("the oldest's end is not reported once")
	}

	if out, err := c.a.EndExternal("other", "ext-1"); len(out) != 0 || err != nil {
		t.Error("another provider ended sessions", out, err)
	}
	if out, err := c.b.EndExternal("basic", "ext-1"); len(out) != 2 || err != nil {
		t.Error(out, err)
	}
	signIn(t, c.a, alice(), "")
	if out, err := c.b.DeleteUser(alice().Subject); len(out) != 1 || err != nil {
		t.Error(out, err)
	}
}

func TestPostgresTimes(t *testing.T) {
	c := twoReplicas(t, "")
	tok, x := signIn(t, c.a, alice(), "")
	for range 3 { // use keeps it alive, at any replica
		c.pass(50 * time.Minute)
		if !alive(t, c.b, tok) {
			t.Fatal("ended while in use")
		}
	}
	c.pass(time.Hour + time.Second)
	var wg sync.WaitGroup // both find it ended: one reports it
	for _, s := range []*Postgres{c.a, c.b, c.a, c.b} {
		wg.Go(func() {
			if _, ok, _ := s.Lookup(tok); ok {
				t.Error("alive after the idle timeout")
			}
			_ = s.sweep("")
		})
	}
	wg.Wait()
	if n := c.ended.count(x.ID, EndIdle); n != 1 {
		t.Errorf("reported %d times", n)
	}

	tok, x, err := c.a.Create("oidc", alice(), "", time.Now().Add(10*time.Minute), time.Now().Add(time.Hour), "", "", "")
	if err != nil || x.AuthTime.After(x.Created) {
		t.Fatal("authTime in the future", x, err)
	}
	c.pass(11 * time.Minute)
	if alive(t, c.b, tok) || c.ended.count(x.ID, EndLifetime) != 1 {
		t.Error("alive after notAfter, or its end not reported once")
	}
}

func TestPostgresChecks(t *testing.T) {
	c := twoReplicas(t, "")
	tok, _ := signIn(t, c.a, alice(), "")
	if c.a.StartCheck(tok, time.Minute) {
		t.Error("checked right after signing in")
	}
	c.pass(2 * time.Minute)
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if []*Postgres{c.a, c.b}[i%2].StartCheck(tok, time.Minute) {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("%d checks at once", n.Load())
	}
	if err := c.a.EndCheck(tok, false, nil); err != nil {
		t.Fatal(err)
	}
	if !c.b.StartCheck(tok, time.Minute) {
		t.Fatal("no check after one that got no answer")
	}
	ops := alice()
	ops.Groups = []string{"group:default/ops"}
	alive(t, c.a, tok)
	if err := c.b.EndCheck(tok, true, &ops); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other replica knows the new groups", rememberFor/2, func() bool {
		x, _, _ := c.a.Lookup(tok)
		return x != nil && slices.Equal(x.Identity.Groups, ops.Groups) && time.Since(x.Checked) < time.Minute
	})
	// A replica that died in a check does not hold the session up for long.
	c.pass(2 * time.Minute)
	if !c.a.StartCheck(tok, time.Minute) || c.b.StartCheck(tok, time.Minute) {
		t.Fatal("want one check")
	}
	c.pass(checkFor + time.Second)
	if !c.b.StartCheck(tok, time.Minute) {
		t.Error("the check of a dead replica is never taken over")
	}
	if err := c.b.EndCheck(tok, true, nil); err != nil || alive(t, c.b, tok) {
		t.Error("alive though the provider ended it", err)
	}
}

// Only a check that found something new tells the other replicas: the
// database commits those one after another, and all who signed in together
// are checked together.
func TestPostgresChecksTellWhatChanged(t *testing.T) {
	c := twoReplicas(t, "")
	c.listen()
	tok, _ := signIn(t, c.a, alice(), "")
	// told is how many notes b heard while do ran, a minute later. One more, sent after
	// them, marks the end.
	told := func(do func()) uint64 {
		t.Helper()
		mark := func() uint64 {
			t.Helper()
			d := digest(rand.Text())
			if err := c.a.db.Do(func(ctx context.Context, q store.Conn) error { return store.Note(ctx, q, sessionsTopic, d) }); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the other replica hears a note", 5*time.Second, func() bool {
				c.b.sessions.mu.Lock()
				defer c.b.sessions.mu.Unlock()
				return c.b.sessions.forgot[d] > 0
			})
			return c.b.sessions.generation()
		}
		c.pass(time.Minute)
		before := mark()
		do()
		return mark() - before - 1
	}
	check := func(id Identity) {
		t.Helper()
		if !c.a.StartCheck(tok, 30*time.Second) {
			t.Fatal("no check was due")
		}
		if err := c.a.EndCheck(tok, true, &id); err != nil {
			t.Fatal(err)
		}
		if x, ok, err := c.a.Lookup(tok); err != nil || !ok || time.Since(x.Checked) > 30*time.Second || !slices.Equal(x.Identity.Groups, id.Groups) {
			t.Fatalf("after the check: %+v, %v, %v", x, ok, err)
		}
	}
	if n := told(func() { check(alice()) }); n != 0 {
		t.Errorf("nothing changed: %d notes", n)
	}
	ops := alice()
	ops.Groups = []string{"ops"}
	if n := told(func() { check(ops) }); n != 1 {
		t.Errorf("new groups: %d notes, want 1", n)
	}
}

func TestPostgresPeople(t *testing.T) {
	c := twoReplicas(t, "")
	sub := alice().Subject
	if ok, err := c.a.SetPreferences(sub, "Asia/Tokyo", ""); ok || err != nil {
		t.Error("set for someone unknown", ok, err)
	}
	if err := c.a.SeenUser("basic", alice(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if u, ok, err := c.b.User(sub); !ok || err != nil || u.Provider != "basic" || time.Since(u.Seen) > time.Minute {
		t.Fatal(u, ok, err)
	}
	if ok, err := c.a.SetPreferences(sub, "Asia/Tokyo", "dark"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	eventually(t, "the other replica knows the preferences", rememberFor/2, func() bool { u, _, _ := c.b.User(sub); return u.Theme == "dark" })
	ops := alice()
	ops.Groups = []string{"group:default/ops"}
	if err := c.b.SeenUser("oidc", ops, time.Now()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other replica knows the new identity, and what they chose stays", rememberFor/2, func() bool {
		u, _, _ := c.a.User(sub)
		return u.Provider == "oidc" && slices.Equal(u.Identity.Groups, ops.Groups) && u.Timezone == "Asia/Tokyo"
	})
	if !c.a.StartUserLookup(sub) || c.b.StartUserLookup(sub) {
		t.Error("want one lookup at a time")
	}
	c.a.EndUserLookup(sub)
	if !c.b.StartUserLookup(sub) {
		t.Error("no lookup after the first ended")
	}
	c.b.CheckedUser(sub, time.Now())
	if u, _, _ := c.b.User(sub); u.Checked.IsZero() {
		t.Error("not noted as checked")
	}
	if err := c.b.ForgetUser(sub); err != nil {
		t.Fatal(err)
	}
	eventually(t, "forgotten at the other replica", rememberFor/2, func() bool { _, ok, _ := c.a.User(sub); return !ok })
}

// Requests of a person write nothing while nothing is new: a save has every
// replica forget them, the one that saved too, and that must not have the
// next request save again.
func TestPostgresPeopleSavedOnce(t *testing.T) {
	c := twoReplicas(t, "")
	c.listen()
	seen := func(s *Postgres, id Identity) {
		t.Helper()
		if err := s.SeenUser("basic", id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// saved names the write that made the person's row.
	saved := func() (tx string) {
		t.Helper()
		if err := c.a.db.Do(func(ctx context.Context, q store.Conn) error {
			return q.QueryRow(ctx, `SELECT xmin::text || '/' || xmax::text FROM people WHERE subject = $1`, alice().Subject).Scan(&tx)
		}); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	unknown := func(s *Postgres) func() bool {
		return func() bool { _, ok := s.people.get(alice().Subject, s.now(), outageFor); return !ok }
	}
	requests := func(what string) {
		t.Helper()
		first := saved()
		for i := range 5 {
			for _, s := range []*Postgres{c.a, c.b} {
				s.people.forget(alice().Subject) // as a note does, whenever it comes
				seen(s, alice())
			}
			if now := saved(); now != first {
				t.Fatalf("%s: request %d saved the person again", what, i+1)
			}
		}
	}
	seen(c.a, alice())
	eventually(t, "the replica that saved hears its own note", 5*time.Second, unknown(c.a))
	requests("after the first")

	// A minute later Seen moves on, once.
	before := saved()
	c.pass(2 * touchEvery)
	seen(c.b, alice())
	if saved() == before {
		t.Error("seen again after two minutes: not saved")
	}
	requests("after a minute")

	// What changed is saved at once, and the other replica hears of it.
	ops := alice()
	ops.Groups = []string{"ops"}
	seen(c.a, ops)
	eventually(t, "the other replica has the new groups", 2*time.Second, func() bool {
		u, ok, err := c.b.User(alice().Subject)
		return err == nil && ok && slices.Equal(u.Identity.Groups, ops.Groups)
	})
}

func TestPostgresLogins(t *testing.T) {
	c := twoReplicas(t, "")
	id, secret, err := c.la.Start("sso", "/next", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.lb.Ticket(id, "other", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Error("another provider's login:", err)
	}
	at := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	ticket, err := c.lb.Ticket(id, "sso", alice(), "sid", time.Time{}, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.la.Ticket(id, "sso", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Error("a second ticket:", err)
	}
	var won atomic.Int32 // brought to both replicas at once, it is good once
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			x, err := []*PostgresLogins{c.la, c.lb}[i%2].Redeem(ticket, secret)
			switch {
			case err == nil:
				won.Add(1)
				if x.Next != "/next" || !x.Reauth || x.ExternalID != "sid" || !x.AuthTime.Equal(at) || !x.NotAfter.IsZero() || x.Identity.Subject != alice().Subject {
					t.Errorf("%+v", x)
				}
			case !errors.Is(err, ErrBadTicket):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("redeemed %d times", won.Load())
	}
	// Another browser's secret spends the ticket.
	id, secret, _ = c.la.Start("sso", "/", false)
	ticket, _ = c.la.Ticket(id, "sso", alice(), "", time.Time{}, time.Time{})
	if _, err := c.la.Redeem(ticket, "other"); !errors.Is(err, ErrBadTicket) {
		t.Error(err)
	}
	if _, err := c.la.Redeem(ticket, secret); !errors.Is(err, ErrBadTicket) {
		t.Error(err)
	}
	id, secret, _ = c.la.Start("sso", "/", false)
	ticket, _ = c.la.Ticket(id, "sso", alice(), "", time.Time{}, time.Time{})
	c.pass(TicketTTL + time.Second)
	if _, err := c.la.Redeem(ticket, secret); !errors.Is(err, ErrBadTicket) {
		t.Error("an old ticket:", err)
	}
}

// TestPostgresKeepsNoSecrets looks for what a browser holds in every table.
func TestPostgresKeepsNoSecrets(t *testing.T) {
	c := twoReplicas(t, "")
	tok, _ := signIn(t, c.a, alice(), "")
	id, secret, _ := c.la.Start("sso", "/", false)
	ticket, _ := c.la.Ticket(id, "sso", alice(), "", time.Time{}, time.Time{})
	for _, table := range []string{"sessions", "people", "logins", "imports", "replicas"} {
		storetest.Exec(t, c.url, fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT FROM %s x WHERE x::text ~ '%s') THEN RAISE 'a secret is in %s'; END IF; END $$`,
			table, strings.Join([]string{tok, id, secret, ticket}, "|"), table))
	}
}

func TestPostgresImport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	f, err := Open(path, policy)
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := signIn(t, f, alice(), "")
	if err := f.SeenUser("basic", alice(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SetPreferences(alice().Subject, "Asia/Tokyo", "dark"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	c := twoReplicas(t, path)
	if !alive(t, c.b, tok) {
		t.Error("signed out by the move to a database")
	}
	if u, ok, err := c.a.User(alice().Subject); !ok || err != nil || u.Theme != "dark" || u.Timezone != "Asia/Tokyo" {
		t.Error(u, ok, err)
	}
	eventually(t, "the file is put aside", 5*time.Second, func() bool { _, err := os.Stat(path); return err != nil })
	if b, err := os.ReadFile(path + ".imported"); err != nil || string(b) != string(raw) {
		t.Error("the file is not kept as it was", err)
	}
	// Were it still there at the next start, a session that ended meanwhile
	// stays ended.
	if _, err := c.a.Delete(tok); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	d := storetest.New(t, c.url)
	again := NewPostgres(d, policy, path)
	storetest.Run(t, d)
	if alive(t, again, tok) {
		t.Error("read in twice")
	}
}

// proxy stands before the database, for an outage.
type proxy struct {
	l    net.Listener
	to   string
	mu   sync.Mutex
	down bool
	open []net.Conn
}

func newProxy(t *testing.T, raw string) (*proxy, string) {
	u, _ := url.Parse(raw)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{l: l, to: u.Host}
	t.Cleanup(func() { l.Close(); p.set(true) })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.down {
				c.Close()
				p.mu.Unlock()
				continue
			}
			s, err := net.Dial("tcp", p.to)
			if err != nil {
				c.Close()
				p.mu.Unlock()
				continue
			}
			p.open = append(p.open, c, s)
			p.mu.Unlock()
			go func() { _, _ = c.(*net.TCPConn).ReadFrom(s); c.Close() }()
			go func() { _, _ = s.(*net.TCPConn).ReadFrom(c); s.Close() }()
		}
	}()
	u.Host = l.Addr().String()
	return p, u.String()
}

func (p *proxy) set(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
	if down {
		for _, c := range p.open {
			c.Close()
		}
		p.open = nil
	}
}

func TestPostgresOutage(t *testing.T) {
	raw := storetest.URL(t)
	p, through := newProxy(t, raw)
	d := storetest.New(t, through)
	s, l := NewPostgres(d, policy, ""), NewPostgresLogins(d)
	var heard atomic.Bool
	d.OnNote("test", func(v string) { heard.Store(v == "x") })
	storetest.Run(t, d)
	tok, _ := signIn(t, s, alice(), "")
	other, _ := signIn(t, s, alice(), "")
	alive(t, s, tok)
	if err := s.SeenUser("basic", alice(), time.Now()); err != nil {
		t.Fatal(err)
	}

	// Its own notes reach this replica too. They come in order, so after a later
	// one none is under way.
	eventually(t, "notes arrive", 5*time.Second, func() bool {
		if err := d.Do(func(ctx context.Context, q store.Conn) error { return store.Note(ctx, q, "test", "x") }); err != nil {
			t.Fatal(err)
		}
		return heard.Load()
	})
	alive(t, s, tok)
	if _, ok, err := s.User(alice().Subject); !ok || err != nil {
		t.Fatal(ok, err)
	}

	p.set(true)
	eventually(t, "the outage is noticed", 10*time.Second, func() bool { _, err := s.Active(); return errors.Is(err, ErrUnavailable) })
	start := time.Now()
	for range 200 {
		if _, ok, err := s.Lookup(tok); !ok || err != nil {
			t.Fatal("a session read just before does not work", err)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("200 requests waited %v for a database that is away", took)
	}
	if _, ok, err := s.Lookup(other); ok || !errors.Is(err, ErrUnavailable) {
		t.Error("one never read:", ok, err)
	}
	if _, ok, err := s.Lookup(rand.Text()); ok || !errors.Is(err, ErrUnavailable) {
		t.Error("an unknown one is told it is signed out:", ok, err)
	}
	if u, ok, err := s.User(alice().Subject); !ok || err != nil || u.Provider != "basic" {
		t.Error(u, ok, err)
	}
	for what, f := range map[string]func() error{
		"Create": func() error {
			_, _, err := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
			return err
		},
		"Delete":         func() error { _, err := s.Delete(tok); return err },
		"DeleteUser":     func() error { _, err := s.DeleteUser(alice().Subject); return err },
		"List":           func() error { _, err := s.List(alice().Subject); return err },
		"Get":            func() error { _, _, err := s.Get("x"); return err },
		"EndCheck":       func() error { return s.EndCheck(tok, true, nil) },
		"SetPreferences": func() error { _, err := s.SetPreferences(alice().Subject, "", ""); return err },
		"Start":          func() error { _, _, err := l.Start("sso", "/", false); return err },
		"Ticket":         func() error { _, err := l.Ticket("x", "sso", alice(), "", time.Time{}, time.Time{}); return err },
		"Redeem":         func() error { _, err := l.Redeem("x", "y"); return err },
	} {
		if err := f(); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if s.StartCheck(other, 0) || s.StartUserLookup(alice().Subject) {
		t.Error("a check began with nowhere to note it")
	}
	// Not for longer than outageFor.
	s.now = func() time.Time { return time.Now().Add(outageFor) }
	if _, ok, err := s.Lookup(tok); ok || !errors.Is(err, ErrUnavailable) {
		t.Error("still in use long into an outage:", ok, err)
	}
	s.now = time.Now

	p.set(false)
	eventually(t, "it works again by itself", 15*time.Second, func() bool { _, ok, err := s.Lookup(other); return ok && err == nil })

	// Signed out elsewhere, right after the outage.
	c2 := storetest.New(t, raw)
	b := NewPostgres(c2, policy, "")
	storetest.Run(t, c2)
	alive(t, s, tok)
	if _, err := b.Delete(tok); err != nil {
		t.Fatal(err)
	}
	eventually(t, "signed out", rememberFor+time.Second, func() bool { return !alive(t, s, tok) })
}

func TestPostgresNeedsNoNotes(t *testing.T) {
	c := twoReplicas(t, "")
	tok, _ := signIn(t, c.a, alice(), "")
	alive(t, c.b, tok)
	// Ended with no note at all, as one that got lost.
	storetest.Exec(t, c.url, `DELETE FROM sessions`)
	eventually(t, "read again", rememberFor+time.Second, func() bool { return !alive(t, c.b, tok) })
}
