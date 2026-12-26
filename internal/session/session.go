// Package session keeps the sign-in sessions core issues for auth providers
// that hand sign-ins to core (manifest auth.sessions: core): who signed in,
// through which provider, and until when. Browsers hold a random token; the
// store keeps only its hash, so a copy of the store cannot be replayed as a
// cookie.
package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
)

// Defaults of Policy.
const (
	DefaultIdleTimeout = 8 * time.Hour
	DefaultMaxAge      = 7 * 24 * time.Hour
	DefaultMaxPerUser  = 20
)

// touchEvery is how stale LastSeen may get: a request moves it on at most
// this often, which bounds how often the store is written.
const touchEvery = time.Minute

// Policy bounds sessions.
type Policy struct {
	IdleTimeout time.Duration // ends a session not used for this long
	MaxAge      time.Duration // ends a session this long after sign-in
	MaxPerUser  int           // a user's oldest sessions end beyond this many
	// Ended, when set, is told of each session that ended by itself: past
	// its lifetime (EndLifetime), idle too long (EndIdle) or one of a
	// user's oldest beyond MaxPerUser (EndLimit). It is called without
	// the store's lock held.
	Ended func(x Session, why string)
}

// Why a session ended by itself, for Policy.Ended.
const (
	EndLifetime = "lifetime"
	EndIdle     = "idle"
	EndLimit    = "limit"
)

// Identity is who signed in, as the provider said.
type Identity struct {
	Subject string   `json:"sub"`
	Groups  []string `json:"groups,omitempty"`
	Name    string   `json:"name,omitempty"`
	Email   string   `json:"email,omitempty"`
	// IdPSubject is the provider's own id of the account, for observers of
	// sign-ins; it never names the user.
	IdPSubject string `json:"idpSubject,omitempty"`
	// Timezone is the IANA zone the provider gave for the user, such as an
	// OIDC zoneinfo claim; "" when it gave none, or none that is one.
	Timezone string `json:"timezone,omitempty"`
}

// Session is one sign-in.
type Session struct {
	ID       string   `json:"id"`       // public: names the session to list and end it, never signs anyone in
	Provider string   `json:"provider"` // the auth provider that signed the user in
	Identity Identity `json:"identity"`
	// ExternalID is the provider's name for the sign-in, such as an OIDC
	// sid, for the provider to end it by.
	ExternalID string    `json:"externalId,omitempty"`
	Created    time.Time `json:"created"`
	// AuthTime is when the user last proved who they are, as the provider
	// said at sign-in: a sign-in through the identity provider's own
	// session may come long after it.
	AuthTime  time.Time `json:"authTime"`
	LastSeen  time.Time `json:"lastSeen"`
	Expires   time.Time `json:"expires"` // absolute: MaxAge after Created, or the provider's notAfter when sooner
	Checked   time.Time `json:"checked"` // when the provider last said it stands: sign-in, or its last revalidation
	IP        string    `json:"ip,omitempty"`
	UserAgent string    `json:"userAgent,omitempty"`
}

// ErrUnavailable is a store that cannot answer now: answer 503, never that
// nobody is signed in.
var ErrUnavailable = store.ErrUnavailable

// Store keeps the sessions and what core knows of the people who had one:
// File for one replica of core, Postgres for any number.
type Store interface {
	// Create starts a session for id, signed in through provider, and
	// returns the token the browser holds. notAfter, when not zero, ends it
	// sooner than MaxAge. authTime is when the user proved who they are;
	// zero, or later than now, is now. replaces, a token the browser held
	// before, is ended, so a sign-in never keeps an older session's token.
	Create(provider string, id Identity, externalID string, notAfter, authTime time.Time, ip, userAgent, replaces string) (string, *Session, error)
	// Lookup returns the session of token when it is in force, marking it
	// used.
	Lookup(token string) (*Session, bool, error)
	// Delete ends the session of token, reporting the session it ended.
	Delete(token string) (*Session, error)
	// Active is how many sessions are in force.
	Active() (int, error)
	// List returns subject's sessions in force, most recently used first.
	List(subject string) ([]Session, error)
	// Get returns the session in force with the public id.
	Get(id string) (*Session, bool, error)
	// DeleteID ends the session with the public id, reporting it.
	DeleteID(id string) (*Session, error)
	// DeleteUser ends all of subject's sessions, reporting them.
	DeleteUser(subject string) ([]*Session, error)
	// EndExternal ends the sessions provider started with externalID,
	// reporting them.
	EndExternal(provider, externalID string) ([]*Session, error)
	// StartCheck reports whether the session of token is due a
	// revalidation, last checked every or longer ago, and no other is under
	// way; it then marks one under way, which EndCheck ends.
	StartCheck(token string, every time.Duration) bool
	// EndCheck ends the revalidation StartCheck began. answered false means
	// the provider could not say, which changes nothing. Otherwise id is who
	// the session is now, or nil when it no longer stands, which ends it.
	EndCheck(token string, answered bool, id *Identity) error

	// SeenUser notes that a user made a signed-in request through provider
	// as id at now, or that provider confirmed them.
	SeenUser(provider string, id Identity, now time.Time) error
	// CheckedUser notes that core asked sub's provider who they are at now.
	CheckedUser(sub string, now time.Time)
	// User answers what core knows of sub.
	User(sub string) (User, bool, error)
	// SetPreferences records the zone and theme sub chose, "" to clear one.
	// It is false when core does not know sub.
	SetPreferences(sub, zone, theme string) (bool, error)
	// ForgetUser drops what core knows of sub, as when their provider says
	// they are gone.
	ForgetUser(sub string) error
	// StartUserLookup reports whether the caller should ask sub's provider
	// who they are now: false while another lookup for sub is under way. A
	// true answer must be followed by EndUserLookup.
	StartUserLookup(sub string) bool
	// EndUserLookup ends a lookup StartUserLookup began.
	EndUserLookup(sub string)

	// Run keeps the store until stop is closed.
	Run(stop <-chan struct{}, logErr func(error))
}

// File holds sessions in memory and in a file, written on every sign-in and
// sign-out and, for LastSeen, at most every touchEvery.
type File struct {
	path   string
	policy Policy
	now    func() time.Time

	mu       sync.Mutex
	byHash   map[string]*Session // by sha256 of the token, hex
	dirty    bool                // LastSeen or a check moved since the last write
	checking map[string]bool     // sessions a revalidation is under way for
	users    map[string]*User    // by sub
	looking  map[string]bool     // users a lookup is under way for
	// ended are the sessions that ended by themselves while the lock was
	// held, for unlock to tell Policy.Ended of.
	ended []endedSession
}

type endedSession struct {
	x   Session
	why string
}

// unlock lets go of the lock, then tells Policy.Ended of the sessions that
// ended while it was held.
func (s *File) unlock() {
	ended := s.ended
	s.ended = nil
	s.mu.Unlock()
	if s.policy.Ended != nil {
		for _, e := range ended {
			s.policy.Ended(e.x, e.why)
		}
	}
}

// endLocked drops the session at h, which ended by itself.
func (s *File) endLocked(h, why string) {
	if x, ok := s.byHash[h]; ok {
		s.ended = append(s.ended, endedSession{*x, why})
		delete(s.byHash, h)
	}
}

// whyEnded says why x, no longer live at now, ended.
func (s *File) whyEnded(x *Session, now time.Time) string {
	if now.Before(x.Expires) {
		return EndIdle
	}
	return EndLifetime
}

// file is the store on disk.
type file struct {
	Sessions map[string]*Session `json:"sessions"`
	Users    map[string]*User    `json:"users,omitempty"`
}

// Open loads the store at path, creating it on first use, and drops the
// sessions that ended while core was down.
func Open(path string, policy Policy) (*File, error) {
	s := &File{path: path, policy: policy, now: time.Now, byHash: map[string]*Session{}, checking: map[string]bool{},
		users: map[string]*User{}, looking: map[string]bool{}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read sessions: %w", err)
	default:
		var f file
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, fmt.Errorf("read sessions %s: %w", path, err)
		}
		if f.Sessions != nil {
			s.byHash = f.Sessions
		}
		if f.Users != nil {
			s.users = f.Users
		}
	}
	s.mu.Lock()
	defer s.unlock()
	s.expireLocked()
	return s, s.writeLocked()
}

// Hash is how the store names the session of token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails on supported platforms
	return base64.RawURLEncoding.EncodeToString(b)
}

// live reports whether x is still in force at now.
func (s *File) live(x *Session, now time.Time) bool {
	return now.Before(x.Expires) && now.Sub(x.LastSeen) < s.policy.IdleTimeout
}

// expireLocked drops the sessions that ended.
func (s *File) expireLocked() {
	now := s.now()
	for h, x := range s.byHash {
		if !s.live(x, now) {
			s.endLocked(h, s.whyEnded(x, now))
		}
	}
}

// Create starts a session for id, signed in through provider, and returns
// the token the browser holds. notAfter, when not zero, ends it sooner than
// MaxAge. authTime is when the user proved who they are; zero, or later
// than now, is now. replaces, a token the browser held before, is ended, so
// a sign-in never keeps an older session's token.
func (s *File) Create(provider string, id Identity, externalID string, notAfter, authTime time.Time, ip, userAgent, replaces string) (string, *Session, error) {
	now := s.now()
	if authTime.IsZero() || authTime.After(now) {
		authTime = now
	}
	x := &Session{
		ID: random(16), Provider: provider, Identity: id, ExternalID: externalID,
		Created: now, AuthTime: authTime, LastSeen: now, Expires: now.Add(s.policy.MaxAge), Checked: now, IP: ip, UserAgent: userAgent,
	}
	if !notAfter.IsZero() && notAfter.Before(x.Expires) {
		x.Expires = notAfter
	}
	token := random(32)
	s.mu.Lock()
	defer s.unlock()
	s.expireLocked()
	if replaces != "" {
		delete(s.byHash, Hash(replaces))
	}
	s.byHash[Hash(token)] = x
	// The user's oldest sessions go beyond MaxPerUser.
	var mine []string
	for h, o := range s.byHash {
		if o.Identity.Subject == id.Subject {
			mine = append(mine, h)
		}
	}
	if extra := len(mine) - s.policy.MaxPerUser; extra > 0 {
		slices.SortFunc(mine, func(a, b string) int { return s.byHash[a].Created.Compare(s.byHash[b].Created) })
		for _, h := range mine[:extra] {
			s.endLocked(h, EndLimit)
		}
	}
	if err := s.writeLocked(); err != nil {
		delete(s.byHash, Hash(token))
		return "", nil, err
	}
	out := *x
	return token, &out, nil
}

// Lookup returns the session of token when it is in force, marking it used.
func (s *File) Lookup(token string) (*Session, bool, error) {
	if token == "" {
		return nil, false, nil
	}
	h := Hash(token)
	now := s.now()
	s.mu.Lock()
	defer s.unlock()
	x, ok := s.byHash[h]
	if !ok {
		return nil, false, nil
	}
	if !s.live(x, now) {
		s.endLocked(h, s.whyEnded(x, now))
		s.dirty = true
		return nil, false, nil
	}
	if now.Sub(x.LastSeen) >= touchEvery {
		x.LastSeen = now
		s.dirty = true
	}
	out := *x
	return &out, true, nil
}

// Delete ends the session of token, reporting the session it ended.
func (s *File) Delete(token string) (*Session, error) {
	if token == "" {
		return nil, nil
	}
	h := Hash(token)
	s.mu.Lock()
	defer s.unlock()
	x, ok := s.byHash[h]
	if !ok {
		return nil, nil
	}
	delete(s.byHash, h)
	return x, s.writeLocked()
}

// Active is how many sessions are in force.
func (s *File) Active() (int, error) {
	now := s.now()
	s.mu.Lock()
	defer s.unlock()
	n := 0
	for _, x := range s.byHash {
		if s.live(x, now) {
			n++
		}
	}
	return n, nil
}

// List returns subject's sessions in force, most recently used first.
func (s *File) List(subject string) ([]Session, error) {
	now := s.now()
	s.mu.Lock()
	defer s.unlock()
	var out []Session
	for _, x := range s.byHash {
		if x.Identity.Subject == subject && s.live(x, now) {
			out = append(out, *x)
		}
	}
	slices.SortFunc(out, func(a, b Session) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return b.Created.Compare(a.Created)
	})
	return out, nil
}

// Get returns the session in force with the public id.
func (s *File) Get(id string) (*Session, bool, error) {
	now := s.now()
	s.mu.Lock()
	defer s.unlock()
	for _, x := range s.byHash {
		if x.ID == id && s.live(x, now) {
			out := *x
			return &out, true, nil
		}
	}
	return nil, false, nil
}

// DeleteID ends the session with the public id, reporting the session it
// ended.
func (s *File) DeleteID(id string) (*Session, error) {
	if id == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.unlock()
	for h, x := range s.byHash {
		if x.ID == id {
			delete(s.byHash, h)
			return x, s.writeLocked()
		}
	}
	return nil, nil
}

// DeleteUser ends all of subject's sessions, reporting those it ended.
func (s *File) DeleteUser(subject string) ([]*Session, error) {
	s.mu.Lock()
	defer s.unlock()
	var out []*Session
	for h, x := range s.byHash {
		if x.Identity.Subject == subject {
			delete(s.byHash, h)
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, s.writeLocked()
}

// EndExternal ends the sessions provider started with externalID, reporting
// those it ended.
func (s *File) EndExternal(provider, externalID string) ([]*Session, error) {
	if externalID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.unlock()
	var out []*Session
	for h, x := range s.byHash {
		if x.Provider == provider && x.ExternalID == externalID {
			delete(s.byHash, h)
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, s.writeLocked()
}

// StartCheck reports whether the session of token is due a revalidation,
// last checked every or longer ago, and no other is under way; it then
// marks one under way, which EndCheck ends.
func (s *File) StartCheck(token string, every time.Duration) bool {
	h := Hash(token)
	s.mu.Lock()
	defer s.unlock()
	x, ok := s.byHash[h]
	if !ok || s.checking[h] || s.now().Sub(x.Checked) < every {
		return false
	}
	s.checking[h] = true
	return true
}

// EndCheck ends the revalidation StartCheck began. answered false means the
// provider could not say, which changes nothing. Otherwise id is who the
// session is now, or nil when it no longer stands, which ends it.
func (s *File) EndCheck(token string, answered bool, id *Identity) error {
	h := Hash(token)
	s.mu.Lock()
	defer s.unlock()
	delete(s.checking, h)
	x, ok := s.byHash[h]
	if !ok || !answered {
		return nil
	}
	if id == nil {
		delete(s.byHash, h)
		return s.writeLocked()
	}
	x.Identity, x.Checked = *id, s.now()
	s.dirty = true
	return nil
}

// Flush writes the LastSeen changes not written yet.
func (s *File) Flush() error {
	s.mu.Lock()
	defer s.unlock()
	if !s.dirty {
		return nil
	}
	s.expireLocked()
	return s.writeLocked()
}

// Run flushes every touchEvery until stop is closed, then once more.
func (s *File) Run(stop <-chan struct{}, logErr func(error)) {
	t := time.NewTicker(touchEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-stop:
			if err := s.Flush(); err != nil {
				logErr(err)
			}
			return
		}
		if err := s.Flush(); err != nil {
			logErr(err)
		}
	}
}

// writeLocked replaces the file with the store, readable by core alone.
func (s *File) writeLocked() error {
	b, err := json.Marshal(file{Sessions: s.byHash, Users: s.users})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".sessions-*")
	if err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("write sessions: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("write sessions: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("write sessions: %w", err)
	}
	s.dirty = false
	return nil
}
