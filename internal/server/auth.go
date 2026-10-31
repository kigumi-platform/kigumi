package server

import (
	"net/http"

	"github.com/kigumi/kigumi/internal/identity"
)

// Authenticator identifies the caller of a proxied request. A nil identity
// with a nil error means the caller is anonymous.
type Authenticator interface {
	Authenticate(r *http.Request) (*identity.Identity, error)
}

// AnonymousAuth treats every request as anonymous.
type AnonymousAuth struct{}

// Authenticate implements Authenticator.
func (AnonymousAuth) Authenticate(*http.Request) (*identity.Identity, error) { return nil, nil }

// DevUserAuth treats every request as coming from User. For local development.
type DevUserAuth struct{ User string }

// Authenticate implements Authenticator.
func (d DevUserAuth) Authenticate(*http.Request) (*identity.Identity, error) {
	return &identity.Identity{Subject: d.User}, nil
}
