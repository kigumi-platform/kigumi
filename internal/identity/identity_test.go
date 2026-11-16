package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func mustSigner(t *testing.T) *Signer {
	t.Helper()
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTrip(t *testing.T) {
	s := mustSigner(t)
	in := Identity{Subject: "alice", Groups: []string{"dev", "ops"}}
	tok, err := s.Sign(in, "grafana", t0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Verify(tok, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if out.Subject != "alice" || strings.Join(out.Groups, ",") != "dev,ops" {
		t.Fatalf("got %+v", out)
	}
}

// Each token has its own jti, which Verify reads back.
func TestTokenID(t *testing.T) {
	s := mustSigner(t)
	seen := map[string]bool{}
	for range 3 {
		tok, jti, err := s.SignID(Identity{Subject: "alice", TokenID: "ignored"}, "grafana", t0)
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.Verify(tok, t0)
		if err != nil {
			t.Fatal(err)
		}
		if len(jti) != 22 || seen[jti] || out.TokenID != jti {
			t.Fatalf("jti %q, read back %q, seen %v", jti, out.TokenID, seen)
		}
		seen[jti] = true
	}
	tok, _ := s.Sign(Identity{Subject: "alice"}, "grafana", t0)
	if out, _ := s.Verify(tok, t0); out.TokenID == "" || seen[out.TokenID] {
		t.Fatalf("Sign's jti %q", out.TokenID)
	}
}

func TestSignClaimsAndHeader(t *testing.T) {
	s := mustSigner(t)
	tok, err := s.Sign(Identity{Subject: "alice"}, "grafana", t0)
	if err != nil {
		t.Fatal(err)
	}
	var claims jwt.RegisteredClaims
	parsed, _, err := jwt.NewParser().ParseUnverified(tok, &claims)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Header["alg"] != "EdDSA" || parsed.Header["kid"] != s.kid {
		t.Fatalf("header %v", parsed.Header)
	}
	if claims.Issuer != "kigumi" || len(claims.Audience) != 1 || claims.Audience[0] != "grafana" || claims.Subject != "alice" {
		t.Fatalf("claims %+v", claims)
	}
	if !claims.IssuedAt.Time.Equal(t0) || !claims.ExpiresAt.Time.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("times %v %v", claims.IssuedAt, claims.ExpiresAt)
	}
}

func TestSignEmptySubject(t *testing.T) {
	if _, err := mustSigner(t).Sign(Identity{}, "x", t0); err == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyRejects(t *testing.T) {
	s := mustSigner(t)
	other := mustSigner(t)
	good, _ := s.Sign(Identity{Subject: "alice"}, "p", t0)
	parts := strings.Split(good, ".")

	// tampered payload: swap in a different subject, keep signature
	payload, _ := json.Marshal(map[string]any{"iss": "kigumi", "sub": "root", "iat": t0.Unix(), "exp": t0.Add(time.Minute).Unix()})
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + parts[2]

	// alg none
	none := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"iss": "kigumi", "sub": "root", "exp": t0.Add(time.Minute).Unix()})
	noneTok, err := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	// HS256 keyed with the public key bytes
	hs := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": "kigumi", "sub": "root", "exp": t0.Add(time.Minute).Unix()})
	hsTok, err := hs.SignedString([]byte(s.pub))
	if err != nil {
		t.Fatal(err)
	}

	// wrong issuer, signed with the right key
	badIss := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{"iss": "evil", "sub": "root", "exp": t0.Add(time.Minute).Unix()})
	badIssTok, _ := badIss.SignedString(s.priv)

	// missing exp
	noExp := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{"iss": "kigumi", "sub": "root"})
	noExpTok, _ := noExp.SignedString(s.priv)

	// kid mismatch
	badKid := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{"iss": "kigumi", "sub": "root", "exp": t0.Add(time.Minute).Unix()})
	badKid.Header["kid"] = "nope"
	badKidTok, _ := badKid.SignedString(s.priv)

	otherTok, _ := other.Sign(Identity{Subject: "alice"}, "p", t0)

	tests := []struct {
		name  string
		token string
		now   time.Time
	}{
		{"expired", good, t0.Add(6 * time.Minute)},
		{"wrong key", otherTok, t0},
		{"tampered", tampered, t0},
		{"alg none", noneTok, t0},
		{"alg HS256", hsTok, t0},
		{"wrong issuer", badIssTok, t0},
		{"missing exp", noExpTok, t0},
		{"kid mismatch", badKidTok, t0},
		{"garbage", "not-a-jwt", t0},
		{"empty", "", t0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.Verify(tt.token, tt.now); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestNewSignerDeterministicKid(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	a, b := NewSigner(priv), NewSigner(priv)
	if a.kid != b.kid || a.kid == "" {
		t.Fatalf("kid %q %q", a.kid, b.kid)
	}
	// 8 bytes base64url no padding = 11 chars
	if len(a.kid) != 11 {
		t.Fatalf("kid len %d", len(a.kid))
	}
}

func TestJWKSHandler(t *testing.T) {
	s := mustSigner(t)
	h := s.JWKSHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var set struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Keys) != 1 {
		t.Fatalf("keys %v", set.Keys)
	}
	k := set.Keys[0]
	if k["kty"] != "OKP" || k["crv"] != "Ed25519" || k["alg"] != "EdDSA" || k["use"] != "sig" || k["kid"] != s.kid {
		t.Fatalf("key %v", k)
	}

	// the published key verifies a signed token
	x, err := base64.RawURLEncoding.DecodeString(k["x"])
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := s.Sign(Identity{Subject: "alice"}, "p", t0)
	parsed, err := jwt.Parse(tok, func(*jwt.Token) (any, error) { return ed25519.PublicKey(x), nil },
		jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithTimeFunc(func() time.Time { return t0 }))
	if err != nil || !parsed.Valid {
		t.Fatalf("verify with JWKS key: %v", err)
	}

	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d", m, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/", nil))
	if rec.Code != 200 {
		t.Fatalf("HEAD %d", rec.Code)
	}
}

func TestGenerateToken(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		tok, err := GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(tok) != 43 || strings.ContainsAny(tok, "=+/") {
			t.Fatalf("bad token %q", tok)
		}
		raw, err := base64.RawURLEncoding.DecodeString(tok)
		if err != nil || len(raw) != 32 {
			t.Fatalf("decode: %v len %d", err, len(raw))
		}
		if seen[tok] {
			t.Fatal("duplicate token")
		}
		seen[tok] = true
	}
}

func TestGuest(t *testing.T) {
	g := Guest()
	if g.Subject != "user:default/guest" || len(g.Groups) != 1 || g.Groups[0] != "group:default/guest" || !g.Guest {
		t.Fatalf("got %+v", g)
	}
	g.Groups[0] = "mutated"
	if Guest().Groups[0] != "group:default/guest" {
		t.Error("Guest shares its Groups slice between calls")
	}
}

func TestGuestClaim(t *testing.T) {
	s := mustSigner(t)
	tests := []struct {
		name      string
		in        Identity
		wantClaim bool
	}{
		{"guest", Guest(), true},
		{"named guest but not a guest", Identity{Subject: "guest", Groups: []string{"guest"}}, false},
		{"user", Identity{Subject: "alice"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tok, err := s.Sign(tc.in, "grafana", t0)
			if err != nil {
				t.Fatal(err)
			}
			mc := jwt.MapClaims{}
			if _, _, err := jwt.NewParser().ParseUnverified(tok, mc); err != nil {
				t.Fatal(err)
			}
			v, present := mc["guest"]
			if present != tc.wantClaim || (present && v != true) {
				t.Errorf("guest claim = %v (present %v), want present %v", v, present, tc.wantClaim)
			}
			out, err := s.Verify(tok, t0)
			if err != nil {
				t.Fatal(err)
			}
			if out.Guest != tc.wantClaim || out.Subject != tc.in.Subject {
				t.Errorf("verified %+v", out)
			}
		})
	}
}

func TestProfileClaims(t *testing.T) {
	s := mustSigner(t)
	in := Identity{Subject: "user:default/alice", Name: "Alice A", Email: "alice@example.com"}
	tok, err := s.Sign(in, "grafana", t0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Verify(tok, t0)
	if err != nil {
		t.Fatal(err)
	}
	if out.Name != "Alice A" || out.Email != "alice@example.com" || out.Scopes != nil || out.Permissions != nil {
		t.Fatalf("got %+v", out)
	}
	tok, _ = s.Sign(Identity{Subject: "user:default/bob"}, "grafana", t0)
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	if strings.Contains(string(payload), `"name"`) || strings.Contains(string(payload), `"email"`) {
		t.Errorf("empty profile claims present: %s", payload)
	}
	tok, _ = s.Sign(Identity{Subject: "user:default/bob", Scopes: []string{"app:read"}, Permissions: []string{"catalog.entity.read"}}, "grafana", t0)
	if out, err := s.Verify(tok, t0); err != nil || !slices.Equal(out.Scopes, []string{"app:read"}) || !slices.Equal(out.Permissions, []string{"catalog.entity.read"}) {
		t.Errorf("scoped: %+v %v", out, err)
	}
}

func TestIdPClaim(t *testing.T) {
	s := mustSigner(t)
	tok, err := s.Sign(Identity{Subject: "user:default/alice", IdP: "auth-oidc"}, "app", t0)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Verify(tok, t0); err != nil || out.IdP != "auth-oidc" {
		t.Fatalf("got %+v %v", out, err)
	}
	tok, _ = s.Sign(Identity{Subject: "user:default/bob"}, "app", t0)
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	if strings.Contains(string(payload), `"idp"`) {
		t.Errorf("empty idp claim present: %s", payload)
	}
}

func TestVerifyForChecksAudience(t *testing.T) {
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.Sign(Identity{Subject: "alice"}, "a", t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyFor(tok, "a", t0); err != nil {
		t.Fatalf("matching audience: %v", err)
	}
	if _, err := s.VerifyFor(tok, "b", t0); err == nil {
		t.Fatal("expected error for another audience")
	}
}
