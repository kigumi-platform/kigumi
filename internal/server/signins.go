package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

// Plugins that provide signin-observer.v1 hear of every sign-in to a session
// core keeps, and of every session check that confirms one, such as a
// catalog source that lists the users who signed in. Core tells them after
// the fact and never waits: whatever they answer, or if they do not, the
// sign-in stands as it is.

const (
	signinObserverCapability = "signin-observer.v1"
	signinsPath              = "/_kigumi/cap/signin-observer.v1/signins"
	signinTimeout            = 5 * time.Second
	maxSigninsInFlight       = 32 // events being delivered; more are dropped
)

const maxIdPSubject = 256

// checkIdPSubject checks the provider's id of an account a plugin hands
// over: at most 256 characters, none of them control characters.
func checkIdPSubject(s string) error {
	if len(s) > maxIdPSubject || strings.ContainsFunc(s, unicode.IsControl) {
		return errors.New("idpSubject is too long or has control characters")
	}
	return nil
}

// Signin is what core tells the observers of one sign-in or session check.
type Signin struct {
	Event      string    `json:"event"`    // signin or revalidate
	Provider   string    `json:"provider"` // the auth plugin
	User       string    `json:"user"`
	IdPSubject string    `json:"idpSubject,omitempty"`
	Groups     []string  `json:"groups"`
	Name       string    `json:"name,omitempty"`
	Email      string    `json:"email,omitempty"`
	Timezone   string    `json:"timezone,omitempty"`
	At         time.Time `json:"at"`
}

// SigninObservers tells the providers of signin-observer.v1 of sign-ins. A
// nil one tells nobody.
type SigninObservers struct {
	reg      *registry.Registry
	log      *slog.Logger
	now      func() time.Time
	inFlight chan struct{}
}

// NewSigninObservers tells reg's providers of signin-observer.v1. log is where
// failures are noted; nil is slog.Default.
func NewSigninObservers(reg *registry.Registry, log *slog.Logger) *SigninObservers {
	if log == nil {
		log = slog.Default()
	}
	return &SigninObservers{reg: reg, log: log, now: time.Now, inFlight: make(chan struct{}, maxSigninsInFlight)}
}

// tell has every observer told, in the background, that provider signed id
// in (event signin) or confirmed its session (event revalidate).
func (o *SigninObservers) tell(event, provider string, id session.Identity) {
	if o == nil || len(o.reg.Providers(signinObserverCapability)) == 0 {
		return
	}
	ev := Signin{Event: event, Provider: provider, User: id.Subject, IdPSubject: id.IdPSubject,
		Groups: id.Groups, Name: id.Name, Email: id.Email, Timezone: id.Timezone, At: o.now().UTC()}
	if ev.Groups == nil {
		ev.Groups = []string{}
	}
	select {
	case o.inFlight <- struct{}{}:
	default:
		o.log.Warn("too many sign-ins to tell observers of at once; this one is not told", "user", id.Subject, "provider", provider)
		return
	}
	go func() {
		defer func() { <-o.inFlight }()
		o.deliver(ev)
	}()
}

// deliver posts ev to each observer that is up, in kigumi.yml order.
func (o *SigninObservers) deliver(ev Signin) {
	for _, name := range o.reg.Providers(signinObserverCapability) {
		e, ok := o.reg.Get(name)
		if !ok {
			continue
		}
		switch o.reg.Status(name) {
		case registry.StatusReady, registry.StatusDegraded:
		default:
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), signinTimeout)
		err := e.Client.Post(ctx, coreCaller, signinsPath, ev)
		cancel()
		if err != nil {
			o.log.Warn("cannot tell a plugin of a sign-in", "plugin", name, "user", ev.User, "error", err)
		}
	}
}
