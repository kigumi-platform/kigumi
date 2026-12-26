package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var policy = Policy{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour, MaxPerUser: 2}

// clock is a time that tests move on.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }
func alice() Identity {
	return Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev"}}
}
func open(t *testing.T, path string) *File {
	t.Helper()
	s, err := Open(path, policy)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kigumi", "sessions.json")
	s := open(t, path)
	c := newClock()
	s.now = c.now

	tok, x, err := s.Create("basic", alice(), "ext-1", time.Time{}, time.Time{}, "10.0.0.1", "curl", "")
	if err != nil || len(tok) < 40 || x.ID == "" || x.Expires != c.t.Add(24*time.Hour) {
		t.Fatalf("%q %+v %v", tok, x, err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), tok) || !strings.Contains(string(b), Hash(tok)) {
		t.Error("the file holds the token, or not its hash")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if got, ok, _ := s.Lookup(tok); !ok || got.Identity.Subject != "user:default/alice" || got.Provider != "basic" || got.ExternalID != "ext-1" {
		t.Fatalf("%+v %v", got, ok)
	}
	if _, ok, _ := s.Lookup("nope"); ok {
		t.Error("unknown token found")
	}

	// Use keeps it alive; idleness ends it.
	c.add(50 * time.Minute)
	if _, ok, _ := s.Lookup(tok); !ok {
		t.Fatal("ended while in use")
	}
	c.add(50 * time.Minute)
	if _, ok, _ := s.Lookup(tok); !ok {
		t.Fatal("ended within the idle timeout of its last use")
	}
	c.add(time.Hour)
	if _, ok, _ := s.Lookup(tok); ok {
		t.Error("alive after the idle timeout")
	}

	// MaxAge ends it however busy, and notAfter sooner.
	tok, _, _ = s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	for range 25 {
		c.add(59 * time.Minute)
		s.Lookup(tok)
	}
	if _, ok, _ := s.Lookup(tok); ok {
		t.Error("alive after MaxAge")
	}
	tok, x, _ = s.Create("oidc", alice(), "", c.t.Add(10*time.Minute), time.Time{}, "", "", "")
	if x.Expires != c.t.Add(10*time.Minute) {
		t.Errorf("notAfter: %v", x.Expires)
	}
	c.add(11 * time.Minute)
	if _, ok, _ := s.Lookup(tok); ok {
		t.Error("alive after notAfter")
	}
}

func TestStoreReplaceAndLimit(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.json"))
	c := newClock()
	s.now = c.now
	old, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	c.add(time.Second)
	tok, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", old)
	if _, ok, _ := s.Lookup(old); ok {
		t.Error("the replaced token still signs in")
	}
	// MaxPerUser 2: a third session ends the oldest.
	c.add(time.Second)
	second, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	c.add(time.Second)
	bob, _, _ := s.Create("basic", Identity{Subject: "user:default/bob"}, "", time.Time{}, time.Time{}, "", "", "")
	c.add(time.Second)
	third, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	for t2, want := range map[string]bool{tok: false, second: true, third: true, bob: true} {
		if _, ok, _ := s.Lookup(t2); ok != want {
			t.Errorf("alive %v, want %v", ok, want)
		}
	}
	if x, err := s.Delete(third); err != nil || x == nil {
		t.Fatal(x, err)
	}
	if _, ok, _ := s.Lookup(third); ok {
		t.Error("alive after Delete")
	}
	if x, err := s.Delete(third); x != nil || err != nil {
		t.Error("deleted twice")
	}
}

func TestStorePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	s := open(t, path)
	tok, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	gone, _, _ := s.Create("basic", Identity{Subject: "user:default/bob"}, "", time.Time{}, time.Time{}, "", "", "")
	s.Delete(gone)
	s2 := open(t, path)
	if x, ok, _ := s2.Lookup(tok); !ok || x.Identity.Groups[0] != "group:default/dev" {
		t.Errorf("after reopening: %+v %v", x, ok)
	}
	if _, ok, _ := s2.Lookup(gone); ok {
		t.Error("a deleted session came back")
	}

	// LastSeen is flushed later, not on every request.
	c := newClock()
	c.t = time.Now().Add(2 * time.Minute)
	s2.now = c.now
	s2.Lookup(tok)
	if !s2.dirty {
		t.Fatal("LastSeen not moved")
	}
	if err := s2.Flush(); err != nil || s2.dirty {
		t.Fatal(err)
	}
	if x, _, _ := open(t, path).Lookup(tok); !x.LastSeen.Equal(c.t) {
		t.Errorf("LastSeen %v, want %v", x.LastSeen, c.t)
	}

	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, policy); err == nil {
		t.Error("a broken file opened")
	}
}

func TestLogins(t *testing.T) {
	l := NewLogins()
	c := newClock()
	l.now = c.now
	id, secret, err := l.Start("basic", "/catalog/", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Ticket(id, "oidc", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Errorf("another provider's ticket: %v", err)
	}
	if _, err := l.Ticket("nope", "basic", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Errorf("unknown login: %v", err)
	}
	ticket, err := l.Ticket(id, "basic", alice(), "sid", time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Ticket(id, "basic", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Errorf("second ticket: %v", err)
	}
	x, err := l.Redeem(ticket, secret)
	if err != nil || x.Provider != "basic" || x.Next != "/catalog/" || x.Identity.Subject != "user:default/alice" || x.ExternalID != "sid" {
		t.Fatalf("%+v %v", x, err)
	}
	if _, err := l.Redeem(ticket, secret); !errors.Is(err, ErrBadTicket) {
		t.Errorf("redeemed twice: %v", err)
	}

	// Another browser's ticket fails, and is spent by the try.
	id, _, _ = l.Start("basic", "/", false)
	ticket, _ = l.Ticket(id, "basic", alice(), "", time.Time{}, time.Time{})
	_, mine, _ := l.Start("basic", "/", false)
	if _, err := l.Redeem(ticket, mine); !errors.Is(err, ErrBadTicket) {
		t.Errorf("another browser's ticket: %v", err)
	}

	// Tickets and sign-ins expire.
	id, secret, _ = l.Start("basic", "/", false)
	ticket, _ = l.Ticket(id, "basic", alice(), "", time.Time{}, time.Time{})
	c.add(TicketTTL)
	if _, err := l.Redeem(ticket, secret); !errors.Is(err, ErrBadTicket) {
		t.Errorf("expired ticket: %v", err)
	}
	id, _, _ = l.Start("basic", "/", false)
	c.add(LoginTTL)
	if _, err := l.Ticket(id, "basic", alice(), "", time.Time{}, time.Time{}); !errors.Is(err, ErrNoLogin) {
		t.Errorf("expired login: %v", err)
	}
}

func TestLoginsBounded(t *testing.T) {
	l := NewLogins()
	c := newClock()
	l.now = c.now
	for range maxLogins {
		if _, _, err := l.Start("basic", "/", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := l.Start("basic", "/", false); !errors.Is(err, ErrTooManyLogins) {
		t.Errorf("over the cap: %v", err)
	}
	c.add(LoginTTL)
	if _, _, err := l.Start("basic", "/", false); err != nil {
		t.Errorf("after the others expired: %v", err)
	}
}

func TestStoreChecks(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.json"))
	c := newClock()
	s.now = c.now
	tok, _, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	if s.StartCheck(tok, time.Minute) {
		t.Fatal("due right after sign-in")
	}
	c.add(time.Minute)
	if !s.StartCheck(tok, time.Minute) || s.StartCheck(tok, time.Minute) {
		t.Fatal("not due, or two checks at once")
	}
	// No answer changes nothing, and lets the next request try again.
	s.EndCheck(tok, false, nil)
	if !s.StartCheck(tok, time.Minute) {
		t.Fatal("not due after an unanswered check")
	}
	ops := Identity{Subject: "user:default/alice", Groups: []string{"group:default/ops"}}
	s.EndCheck(tok, true, &ops)
	if x, _, _ := s.Lookup(tok); x.Identity.Groups[0] != "group:default/ops" || !x.Checked.Equal(c.t) {
		t.Errorf("after the check: %+v", x)
	}
	c.add(time.Minute)
	s.StartCheck(tok, time.Minute)
	s.EndCheck(tok, true, nil)
	if _, ok, _ := s.Lookup(tok); ok {
		t.Error("alive after the provider ended it")
	}
	if s.StartCheck("nope", 0) {
		t.Error("an unknown session is due")
	}
}

func TestStoreEndExternal(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.json"))
	a, _, _ := s.Create("oidc", alice(), "h1", time.Time{}, time.Time{}, "", "", "")
	b, _, _ := s.Create("oidc", alice(), "h2", time.Time{}, time.Time{}, "", "", "")
	other, _, _ := s.Create("basic", Identity{Subject: "user:default/bob"}, "h1", time.Time{}, time.Time{}, "", "", "")
	if x, err := s.EndExternal("oidc", "h1"); err != nil || len(x) != 1 || x[0].ExternalID != "h1" {
		t.Fatal(x, err)
	}
	for tok, want := range map[string]bool{a: false, b: true, other: true} {
		if _, ok, _ := s.Lookup(tok); ok != want {
			t.Errorf("alive %v, want %v", ok, want)
		}
	}
	if x, _ := s.EndExternal("oidc", ""); x != nil {
		t.Error("an empty externalId ended sessions")
	}
}

func TestStoreListAndDelete(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.json"))
	c := newClock()
	s.now = c.now
	old, a, _ := s.Create("basic", alice(), "", time.Time{}, time.Time{}, "", "", "")
	c.add(2 * time.Minute)
	_, b, _ := s.Create("oidc", alice(), "", time.Time{}, time.Time{}, "", "", "")
	_, bob, _ := s.Create("basic", Identity{Subject: "user:default/bob"}, "", time.Time{}, time.Time{}, "", "", "")
	if l, _ := s.List("user:default/alice"); len(l) != 2 || l[0].ID != b.ID || l[1].ID != a.ID {
		t.Fatalf("list %+v", l)
	}
	c.add(2 * time.Minute)
	s.Lookup(old) // used last, so first
	if l, _ := s.List("user:default/alice"); l[0].ID != a.ID {
		t.Errorf("not by last use: %+v", l)
	}
	if x, ok, _ := s.Get(bob.ID); !ok || x.Identity.Subject != "user:default/bob" {
		t.Errorf("get %+v %v", x, ok)
	}
	if _, ok, _ := s.Get("nope"); ok {
		t.Error("unknown id found")
	}
	if x, err := s.DeleteID(a.ID); err != nil || x == nil || x.ID != a.ID {
		t.Fatal(x, err)
	}
	if _, ok, _ := s.Lookup(old); ok {
		t.Error("alive after DeleteID")
	}
	if x, _ := s.DeleteID(a.ID); x != nil {
		t.Error("deleted twice")
	}
	if x, err := s.DeleteUser("user:default/alice"); err != nil || len(x) != 1 || x[0].ID != b.ID {
		t.Fatal(x, err)
	}
	if l, _ := s.List("user:default/alice"); len(l) != 0 {
		t.Errorf("left %+v", l)
	}
	if l, _ := s.List("user:default/bob"); len(l) != 1 {
		t.Errorf("bob's ended too: %+v", l)
	}
}

func TestUsers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	s := open(t, path)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	alice := Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev"}}
	if err := s.SeenUser("basic", alice, t0); err != nil {
		t.Fatal(err)
	}
	// The same identity moves Seen on at most every touchEvery, written
	// with the next flush.
	s.SeenUser("basic", alice, t0.Add(30*time.Second))
	if u, _, _ := s.User(alice.Subject); !u.Seen.Equal(t0) {
		t.Errorf("seen %v, want %v", u.Seen, t0)
	}
	s.SeenUser("basic", alice, t0.Add(2*time.Minute))
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if u, ok, _ := open(t, path).User(alice.Subject); !ok || !u.Seen.Equal(t0.Add(2*time.Minute)) || u.Provider != "basic" {
		t.Errorf("reopened %+v %v", u, ok)
	}
	// A change of groups is written at once.
	ops := alice
	ops.Groups = []string{"group:default/ops"}
	s.SeenUser("basic", ops, t0.Add(3*time.Minute))
	if u, _, _ := open(t, path).User(alice.Subject); !slices.Equal(u.Identity.Groups, ops.Groups) {
		t.Errorf("reopened %+v", u)
	}
	if !s.StartUserLookup(alice.Subject) || s.StartUserLookup(alice.Subject) {
		t.Error("a second lookup started while one is under way")
	}
	s.EndUserLookup(alice.Subject)
	if !s.StartUserLookup(alice.Subject) {
		t.Error("no lookup after the last ended")
	}
	if err := s.ForgetUser(alice.Subject); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := open(t, path).User(alice.Subject); ok {
		t.Error("forgotten user still known")
	}
}

// Policy.Ended hears of each session that ended by itself, and why: idle,
// past its lifetime, or beyond MaxPerUser; not of one deleted.
func TestEnded(t *testing.T) {
	var ended []string
	p := policy
	p.Ended = func(x Session, why string) { ended = append(ended, x.ExternalID+" "+why) }
	s, err := Open(filepath.Join(t.TempDir(), "sessions.json"), p)
	if err != nil {
		t.Fatal(err)
	}
	c := newClock()
	s.now = c.now
	create := func(ext string) string {
		t.Helper()
		c.add(time.Minute)
		tok, _, err := s.Create("basic", alice(), ext, time.Time{}, time.Time{}, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	idle := create("idle")
	c.add(2 * time.Hour)
	if _, ok, _ := s.Lookup(idle); ok {
		t.Fatal("idle session alive")
	}
	create("first")
	create("second")
	last := create("third")   // beyond MaxPerUser 2: first, the oldest, ends
	gone := create("deleted") // and second
	if _, err := s.Delete(gone); err != nil {
		t.Fatal(err)
	}
	for range 30 { // in use, so idleness never ends it; its lifetime does
		c.add(55 * time.Minute)
		s.Lookup(last)
	}
	want := []string{"idle idle", "first limit", "second limit", "third lifetime"}
	if !slices.Equal(ended, want) {
		t.Errorf("ended %v, want %v", ended, want)
	}
}
