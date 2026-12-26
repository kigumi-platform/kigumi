package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

// credentialError refuses a delegated credential: 401 with its code.
type credentialError struct {
	code, msg string
}

func (e *credentialError) Error() string { return e.code + ": " + e.msg }

// writeCredentialError answers 401 when err refuses a credential, and
// reports whether it did.
func writeCredentialError(w http.ResponseWriter, err error) bool {
	var ce *credentialError
	if !errors.As(err, &ce) {
		return false
	}
	writeError(w, http.StatusUnauthorized, ce.code, ce.msg)
	return true
}

func (a PluginAuth) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a PluginAuth) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// owner gives a delegated credential its owner as core knows them now, not
// as they were when the credential was made: with users: catalog, from the
// catalog (find has done that); otherwise from the owner's latest
// signed-in request, or their auth provider's latest answer to auth.v1
// user, which core asks again once what it knows is older than
// OwnerRefresh. A credential whose owner core does not know, whose
// provider no longer knows them, or who was neither seen nor confirmed for
// OwnerMaxIdle is refused.
func (a PluginAuth) owner(r *http.Request, id *identity.Identity) (*identity.Identity, error) {
	u, known, err := a.Sessions.User(id.Subject)
	if err != nil {
		return nil, fmt.Errorf("%w: a credential's owner: %w", ErrAuthUnavailable, err)
	}
	if !known {
		return nil, &credentialError{"reauthentication_required", "this credential's owner must sign in again before it works"}
	}
	now := a.clock()
	if now.Sub(latest(u.Seen, u.Checked)) >= a.OwnerRefresh {
		if e, ok := a.lookupProvider(u.Provider); ok && a.Sessions.StartUserLookup(id.Subject) {
			who, answer, err := a.lookup(r.Context(), e, id.Subject)
			a.Sessions.EndUserLookup(id.Subject)
			a.Sessions.CheckedUser(id.Subject, now)
			switch answer {
			case lookupGone:
				if err := a.Sessions.ForgetUser(id.Subject); err != nil {
					a.log().Warn("cannot save what core knows of a user", "user", id.Subject, "error", err)
				}
				a.log().Info("credential refused: its owner's auth plugin no longer knows them", "user", id.Subject, "provider", u.Provider)
				return nil, &credentialError{"reauthentication_required", "this credential's owner must sign in again: their sign-in provider no longer knows them"}
			case lookupFound:
				if err := a.Sessions.SeenUser(u.Provider, *who, now); err != nil {
					a.log().Warn("cannot save what core knows of a user", "user", id.Subject, "error", err)
				}
				u = session.User{Provider: u.Provider, Identity: *who, Seen: now}
			case lookupUnknown:
				a.log().Debug("a credential's owner's auth plugin cannot say who they are now", "user", id.Subject, "provider", u.Provider)
			default:
				a.log().Warn("cannot ask who a credential's owner is now; using what core knows", "user", id.Subject, "provider", u.Provider, "error", err)
			}
		}
	}
	if a.OwnerMaxIdle > 0 && now.Sub(u.Seen) >= a.OwnerMaxIdle {
		days := int(a.OwnerMaxIdle.Hours() / 24)
		return nil, &credentialError{"reauthentication_required", "this credential's owner has not signed in for " + strconv.Itoa(days) + " days; they must sign in again before it works"}
	}
	if a.Catalog == nil || a.UnknownUsersFromClaims && !a.inCatalog(r.Context(), id.Subject) {
		id.Groups, id.Name, id.Email = u.Identity.Groups, u.Identity.Name, u.Identity.Email
	}
	return id, nil
}

// inCatalog reports whether sub has a User entity, as identityOf found it.
func (a PluginAuth) inCatalog(ctx context.Context, sub string) bool {
	ref, err := entityref.Parse(sub, "user")
	if err != nil {
		return false
	}
	id, err := a.resolveFromCatalog(ctx, ref)
	return err == nil && id != nil
}

// lookupProvider is the auth provider named name, when it answers auth.v1 user
// and is up.
func (a PluginAuth) lookupProvider(name string) (*registry.Entry, bool) {
	e, ok := a.Registry.Get(name)
	if !ok || !a.Registry.Provides(name, authCapability) || e.Manifest == nil || e.Manifest.Auth == nil || !e.Manifest.Auth.Lookup {
		return nil, false
	}
	switch a.Registry.Status(name) {
	case registry.StatusReady, registry.StatusDegraded:
		return e, true
	}
	return nil, false
}

// lookupAnswer is what a provider said of a user.
type lookupAnswer int

const (
	lookupFailed  lookupAnswer = iota // no usable answer
	lookupFound                       // who they are now
	lookupGone                        // it no longer knows them
	lookupUnknown                     // it cannot say, such as for want of a refresh token
)

// lookup asks provider e who sub is now; who is set when it found them,
// err when it failed. The provider may change groups and profile, never
// the user.
func (a PluginAuth) lookup(parent context.Context, e *registry.Entry, sub string) (who *session.Identity, answer lookupAnswer, err error) {
	ctx, cancel := context.WithTimeout(parent, a.timeoutOrDefault())
	defer cancel()
	lane := a.settings().IdentityPrefixes.lane(e.Name)
	theirs, err := lane.toPlugin(sub)
	if err != nil {
		return nil, lookupFailed, err
	}
	var raw map[string]json.RawMessage
	if err := e.Client.PostJSON(ctx, userPath, map[string]string{"sub": theirs}, &raw); err != nil {
		return nil, lookupFailed, err
	}
	if string(raw["unknown"]) == "true" {
		return nil, lookupUnknown, nil
	}
	rawID, ok := raw["identity"]
	if !ok {
		return nil, lookupFailed, errors.New("answered no identity key")
	}
	if string(rawID) == "null" {
		return nil, lookupGone, nil
	}
	var pid providerIdentity
	if err := json.Unmarshal(rawID, &pid); err != nil {
		return nil, lookupFailed, err
	}
	id, err := sessionIdentity(ctx, pid, lane, a.GroupMap, e.Name)
	if err == nil && id.Subject != sub {
		err = fmt.Errorf("answered for %s", id.Subject)
	}
	if err != nil {
		return nil, lookupFailed, err
	}
	return &id, lookupFound, nil
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
