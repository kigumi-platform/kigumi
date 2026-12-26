package session

import (
	"crypto/subtle"
	"errors"
	"sync"
	"time"
)

const (
	// LoginTTL is how long a sign-in may take at the provider.
	LoginTTL = 10 * time.Minute
	// TicketTTL is how long the browser has to bring a ticket to core.
	TicketTTL = time.Minute
	// maxLogins caps sign-ins in progress, so visitors starting sign-ins
	// cannot grow memory without bound.
	maxLogins = 10000
)

// Errors of Logins.
var (
	ErrTooManyLogins = errors.New("too many sign-ins in progress")
	ErrNoLogin       = errors.New("no such sign-in in progress")
	ErrBadTicket     = errors.New("the ticket is unknown, used or expired, or belongs to another browser")
)

// Login is a sign-in in progress: started by core for one browser, finished
// by the provider with a ticket the browser brings back to core.
type Login struct {
	Provider   string
	Next       string // where the browser goes once signed in
	Identity   Identity
	ExternalID string
	NotAfter   time.Time
	AuthTime   time.Time // when the user proved who they are, as the provider says; zero for now
	// Reauth is a sign-in started to prove again who the user is, for an
	// action that asks for a recent one.
	Reauth bool

	secret  string // sha256 of the browser's login cookie, which must come back with the ticket
	ticket  string // sha256 of the ticket, once the provider asked for it
	expires time.Time
}

// Logins holds sign-ins in progress.
type Logins interface {
	// Start begins a sign-in through provider for a browser, returning the
	// login id the provider is given and the secret the browser keeps in a
	// cookie.
	Start(provider, next string, reauth bool) (id, secret string, err error)
	// Ticket records who signed in for login id, which provider must have
	// been started for, and returns the ticket the browser brings to core. A
	// login gets one ticket.
	Ticket(id, provider string, who Identity, externalID string, notAfter, authTime time.Time) (string, error)
	// Redeem ends the sign-in of ticket, which the browser holding secret
	// brings, and returns it. A ticket is redeemed once, whatever the
	// outcome.
	Redeem(ticket, secret string) (*Login, error)
}

// MemoryLogins holds sign-ins in progress in memory: a restart only makes
// the ones under way start again.
type MemoryLogins struct {
	now func() time.Time

	mu       sync.Mutex
	byID     map[string]*Login
	byTicket map[string]string // ticket hash to login id
}

// NewLogins returns an empty MemoryLogins.
func NewLogins() *MemoryLogins {
	return &MemoryLogins{now: time.Now, byID: map[string]*Login{}, byTicket: map[string]string{}}
}

func (l *MemoryLogins) expireLocked(now time.Time) {
	for id, x := range l.byID {
		if !now.Before(x.expires) {
			delete(l.byID, id)
			delete(l.byTicket, x.ticket)
		}
	}
}

// Start begins a sign-in through provider for a browser, returning the
// login id the provider is given and the secret the browser keeps in a
// cookie.
func (l *MemoryLogins) Start(provider, next string, reauth bool) (id, secret string, err error) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.byID) >= maxLogins {
		l.expireLocked(now)
		if len(l.byID) >= maxLogins {
			return "", "", ErrTooManyLogins
		}
	}
	id, secret = random(16), random(32)
	l.byID[id] = &Login{Provider: provider, Next: next, Reauth: reauth, secret: Hash(secret), expires: now.Add(LoginTTL)}
	return id, secret, nil
}

// Ticket records who signed in for login id, which provider must have been
// started for, and returns the ticket the browser brings to core. A login
// gets one ticket.
func (l *MemoryLogins) Ticket(id, provider string, who Identity, externalID string, notAfter, authTime time.Time) (string, error) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	x, ok := l.byID[id]
	if !ok || x.Provider != provider || x.ticket != "" || !now.Before(x.expires) {
		return "", ErrNoLogin
	}
	ticket := random(32)
	x.Identity, x.ExternalID, x.NotAfter, x.AuthTime = who, externalID, notAfter, authTime
	x.ticket = Hash(ticket)
	x.expires = now.Add(TicketTTL)
	l.byTicket[x.ticket] = id
	return ticket, nil
}

// Redeem ends the sign-in of ticket, which the browser holding secret
// brings, and returns it. A ticket is redeemed once, whatever the outcome.
func (l *MemoryLogins) Redeem(ticket, secret string) (*Login, error) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	h := Hash(ticket)
	id, ok := l.byTicket[h]
	if !ok {
		return nil, ErrBadTicket
	}
	x := l.byID[id]
	delete(l.byTicket, h)
	delete(l.byID, id)
	if x == nil || !now.Before(x.expires) || subtle.ConstantTimeCompare([]byte(Hash(secret)), []byte(x.secret)) != 1 {
		return nil, ErrBadTicket
	}
	return x, nil
}
