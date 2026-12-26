// Package identity signs and verifies the short-lived identity JWTs core
// forwards to plugins, and generates random plugin bearer tokens.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer   = "kigumi"
	tokenTTL = 5 * time.Minute
)

// TokenTTL is how long a signed identity is valid.
const TokenTTL = tokenTTL

// Identity is the authenticated user forwarded to plugins.
type Identity struct {
	Subject string   `json:"sub"`
	Groups  []string `json:"groups,omitempty"`
	Guest   bool     `json:"guest,omitempty"` // set by core only, when an auth provider answers {"guest": true}
	Name    string   `json:"name,omitempty"`
	Email   string   `json:"email,omitempty"`
	// Picture is the user's inline image, for /_kigumi/me. It is too big for
	// the token plugins get, so Sign leaves it out.
	Picture string `json:"-"`
	// IdP is the auth.v1 provider (plugin name) that authenticated the
	// request; set by core only.
	IdP string `json:"idp,omitempty"`
	// Scopes and Permissions narrow what the caller may do, as for a
	// scoped API token; set by core from the auth provider's answer, and
	// empty for no limit. Scopes are <plugin>:read or <plugin>:write (* for
	// every plugin, core for core's own API); Permissions are the only
	// permissions any check may allow, plugin.access aside.
	Scopes      []string `json:"scopes,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	// Withheld are permissions no check may allow, whoever holds them:
	// those of a contract a plugin did not take for a person when it called
	// the contract's provider for them (manifest delegation), gathered
	// along the call. Set by core only.
	Withheld []string `json:"withheld,omitempty"`
	// Credential is the auth provider's name for the credential the caller
	// used, such as an API token's id, so core can rate-limit it on its
	// own. Core only; never signed.
	Credential string `json:"-"`
	// Delegated is true for a credential that acts as a user who signed in
	// earlier, such as an API token, rather than a sign-in now. Core gives
	// it the user's groups and profile as it knows them now.
	Delegated bool `json:"-"`
	// AuthTime is when the user last proved who they are, for a browser
	// session core keeps; zero otherwise. RecentSignIn says it is within
	// core's auth.sessions.recentSignIn, for actions that ask for a recent
	// sign-in. Set by core only.
	AuthTime     time.Time `json:"-"`
	RecentSignIn bool      `json:"-"`
	// TokenID is the jti of the token Verify read it from: each token core
	// signs has its own, so core can tell which call a plugin forwards it
	// from. Never signed from here; Sign makes a new one.
	TokenID string `json:"-"`
	// Session is the id, never the token, of the browser session core
	// keeps that the request came with, for the audit trail. Core only;
	// never signed.
	Session string `json:"-"`
}

// ServiceAccountKind is the kind of a service account's sub,
// serviceaccount:<namespace>/<name>: a non-human identity, never a person.
const ServiceAccountKind = "serviceaccount"

// ServiceAccount reports whether id is a service account's.
func (id Identity) ServiceAccount() bool {
	return strings.HasPrefix(id.Subject, ServiceAccountKind+":")
}

// PluginKind is the kind of a plugin's own sub, plugin:default/<name>,
// which core signs for a plugin's capability calls made for no user, so
// providers and policies see which plugin asks. Only core makes one: auth
// providers hand over users and service accounts.
const PluginKind = "plugin"

// Plugin is plugin name's own identity.
func Plugin(name string) Identity {
	return Identity{Subject: PluginKind + ":default/" + name, Name: name}
}

// Plugin reports whether id is a plugin's own.
func (id Identity) Plugin() bool {
	return strings.HasPrefix(id.Subject, PluginKind+":")
}

// Guest returns the canonical guest identity, which core signs when an auth
// provider answers {"guest": true}.
func Guest() Identity {
	return Identity{Subject: "user:default/guest", Groups: []string{"group:default/guest"}, Guest: true}
}

type claims struct {
	Groups      []string `json:"groups,omitempty"`
	Guest       bool     `json:"guest,omitempty"`
	Name        string   `json:"name,omitempty"`
	Email       string   `json:"email,omitempty"`
	IdP         string   `json:"idp,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	Withheld    []string `json:"withheld,omitempty"`
	// AuthTime is OpenID Connect's auth_time: when the user last proved
	// who they are.
	AuthTime     *jwt.NumericDate `json:"auth_time,omitempty"`
	RecentSignIn bool             `json:"recentSignIn,omitempty"`
	jwt.RegisteredClaims
}

// Signer signs and verifies identity tokens with an Ed25519 key.
type Signer struct {
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	kid   string
	peers Peers
}

// Peers are the public keys of the other replicas of core.
type Peers interface {
	// Key is the key kid, nil when no replica has it.
	Key(kid string) ed25519.PublicKey
	// Keys are the keys of all replicas by kid.
	Keys() map[string]ed25519.PublicKey
}

// SetPeers has the Signer accept and publish what other replicas of core sign
// with. Call it before the Signer is used.
func (s *Signer) SetPeers(p Peers) { s.peers = p }

// KeyID names the key it signs with.
func (s *Signer) KeyID() string { return s.kid }

// PublicKey is the public half of the key it signs with.
func (s *Signer) PublicKey() ed25519.PublicKey { return s.pub }

// NewSigner returns a Signer for key.
func NewSigner(key ed25519.PrivateKey) *Signer {
	pub := key.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	return &Signer{priv: key, pub: pub, kid: base64.RawURLEncoding.EncodeToString(sum[:8])}
}

// GenerateSigner returns a Signer with a freshly generated key.
func GenerateSigner() (*Signer, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	return NewSigner(priv), nil
}

// Sign returns a JWT for id, addressed to audience, valid for five minutes from now.
func (s *Signer) Sign(id Identity, audience string, now time.Time) (string, error) {
	tok, _, err := s.SignID(id, audience, now)
	return tok, err
}

// SignID is Sign that also returns the token's jti, which is new and
// random for each token.
func (s *Signer) SignID(id Identity, audience string, now time.Time) (token, jti string, err error) {
	if id.Subject == "" {
		return "", "", errors.New("sign identity: empty subject")
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("sign identity: %w", err)
	}
	jti = base64.RawURLEncoding.EncodeToString(b[:])
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims{
		Groups:       id.Groups,
		Guest:        id.Guest,
		Name:         id.Name,
		Email:        id.Email,
		IdP:          id.IdP,
		Scopes:       id.Scopes,
		Permissions:  id.Permissions,
		Withheld:     id.Withheld,
		AuthTime:     authTime(id.AuthTime),
		RecentSignIn: id.RecentSignIn,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   id.Subject,
			Audience:  jwt.ClaimStrings{audience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(tokenTTL)),
			ID:        jti,
		},
	})
	tok.Header["kid"] = s.kid
	out, err := tok.SignedString(s.priv)
	if err != nil {
		return "", "", fmt.Errorf("sign identity: %w", err)
	}
	return out, jti, nil
}

func authTime(t time.Time) *jwt.NumericDate {
	if t.IsZero() {
		return nil
	}
	return jwt.NewNumericDate(t)
}

// Verify checks signature, algorithm, issuer and expiry (not audience) and
// returns the identity, using now as the clock.
func (s *Signer) Verify(token string, now time.Time) (Identity, error) {
	return s.verify(token, now)
}

// VerifyFor is Verify that also requires the audience to be audience.
func (s *Signer) VerifyFor(token, audience string, now time.Time) (Identity, error) {
	return s.verify(token, now, jwt.WithAudience(audience))
}

func (s *Signer) verify(token string, now time.Time, opts ...jwt.ParserOption) (Identity, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(t *jwt.Token) (any, error) {
		kid, ok := t.Header["kid"]
		if !ok || kid == s.kid {
			return s.pub, nil
		}
		if id, ok := kid.(string); ok && s.peers != nil {
			if k := s.peers.Key(id); k != nil {
				return k, nil
			}
		}
		return nil, errors.New("unknown kid")
	}, append([]jwt.ParserOption{
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	}, opts...)...)
	if err != nil {
		return Identity{}, fmt.Errorf("verify identity: %w", err)
	}
	if c.Subject == "" {
		return Identity{}, errors.New("verify identity: empty subject")
	}
	id := Identity{Subject: c.Subject, Groups: c.Groups, Guest: c.Guest, Name: c.Name, Email: c.Email, IdP: c.IdP, Scopes: c.Scopes, Permissions: c.Permissions, Withheld: c.Withheld, RecentSignIn: c.RecentSignIn, TokenID: c.ID}
	if c.AuthTime != nil {
		id.AuthTime = c.AuthTime.Time
	}
	return id, nil
}

// JWKSHandler serves the public keys, its own and those of the other replicas,
// as a JWK Set.
func (s *Signer) JWKSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		keys := []map[string]string{jwk(s.kid, s.pub)}
		if s.peers != nil {
			all := s.peers.Keys()
			for _, kid := range slices.Sorted(maps.Keys(all)) {
				if kid != s.kid {
					keys = append(keys, jwk(kid, all[kid]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
}

func jwk(kid string, pub ed25519.PublicKey) map[string]string {
	return map[string]string{"kty": "OKP", "crv": "Ed25519", "x": base64.RawURLEncoding.EncodeToString(pub), "kid": kid, "alg": "EdDSA", "use": "sig"}
}

// GenerateToken returns 32 random bytes, base64url-encoded without padding.
func GenerateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
