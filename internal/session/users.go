package session

import (
	"slices"
	"time"
)

// User is what core last knew of a signed-in user: who they were at their
// latest signed-in request, or when their provider last confirmed them. A
// delegated credential, such as an API token, acts as its owner as known
// here, so it follows the owner's groups as they change and stops when the
// owner goes quiet.
type User struct {
	Provider string    `json:"provider"` // the auth provider that last signed them in
	Identity Identity  `json:"identity"`
	Seen     time.Time `json:"seen"` // their latest signed-in request, or the provider's latest confirmation
	// Checked is when core last asked the provider who they are, whatever
	// the answer, so a provider that cannot say is not asked again at once.
	Checked time.Time `json:"checked,omitzero"`
	// Timezone is the IANA zone the user chose for themselves, "" for none.
	Timezone string `json:"timezone,omitempty"`
	// Theme is the theme the user chose for pages, "light" or "dark"; ""
	// follows their device.
	Theme string `json:"theme,omitempty"`
}

// SeenUser notes that a user made a signed-in request through provider as
// id at now, or that provider confirmed them. A change of identity or
// provider is written at once; otherwise Seen moves at most every
// touchEvery, written with the next flush.
func (s *File) SeenUser(provider string, id Identity, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[id.Subject]
	if ok && u.Provider == provider && sameIdentity(u.Identity, id) {
		if now.Sub(u.Seen) >= touchEvery {
			u.Seen = now
			s.dirty = true
		}
		return nil
	}
	nu := &User{Provider: provider, Identity: id, Seen: now}
	if ok {
		// What they chose stays, whoever signs them in.
		nu.Timezone, nu.Theme = u.Timezone, u.Theme
	}
	s.users[id.Subject] = nu
	s.dirty = true // a failed write is retried at the next flush
	return s.writeLocked()
}

// CheckedUser notes that core asked sub's provider who they are at now,
// written with the next flush.
func (s *File) CheckedUser(sub string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[sub]; ok {
		u.Checked = now
		s.dirty = true
	}
}

// User answers what core knows of sub.
func (s *File) User(sub string) (User, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[sub]
	if !ok {
		return User{}, false, nil
	}
	return *u, true, nil
}

// SetPreferences records the zone and theme sub chose, "" to clear one,
// written at once.
// It is false when core does not know sub.
func (s *File) SetPreferences(sub, zone, theme string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[sub]
	if !ok {
		return false, nil
	}
	if u.Timezone == zone && u.Theme == theme {
		return true, nil
	}
	u.Timezone, u.Theme = zone, theme
	s.dirty = true
	return true, s.writeLocked()
}

// ForgetUser drops what core knows of sub, as when their provider says they
// are gone.
func (s *File) ForgetUser(sub string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[sub]; !ok {
		return nil
	}
	delete(s.users, sub)
	return s.writeLocked()
}

// StartUserLookup reports whether the caller should ask sub's provider who
// they are now: false while another lookup for sub is under way. A true
// answer must be followed by EndUserLookup.
func (s *File) StartUserLookup(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looking[sub] {
		return false
	}
	s.looking[sub] = true
	return true
}

// EndUserLookup ends a lookup StartUserLookup began.
func (s *File) EndUserLookup(sub string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.looking, sub)
}

func sameIdentity(a, b Identity) bool {
	return a.Subject == b.Subject && a.Name == b.Name && a.Email == b.Email && a.Timezone == b.Timezone && slices.Equal(a.Groups, b.Groups)
}
