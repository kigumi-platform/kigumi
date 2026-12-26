package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

func TestIdentityLane(t *testing.T) {
	prefixes := IdentityPrefixes{"google": "partner", "github": "gh"}
	ref := func(s, kind string) entityref.Ref {
		r, err := entityref.Parse(s, kind)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	tests := []struct {
		name      string
		plugin    string
		in        string
		kind      string
		delegated bool
		want      string // "" for refused
	}{
		{"prefixed user", "google", "carol", "user", false, "user:default/partner.carol"},
		{"prefixed group", "google", "dev", "group", false, "group:default/partner.dev"},
		{"prefixed name with a dot", "google", "carol.smith", "user", false, "user:default/partner.carol.smith"},
		{"prefixed and too long", "google", strings.Repeat("a", 60), "user", false, ""},
		{"prefixed in another namespace", "google", "user:corp/carol", "user", false, ""},
		{"unprefixed user", "basic", "carol", "user", false, "user:default/carol"},
		{"unprefixed claims a prefixed user", "basic", "partner.carol", "user", false, ""},
		{"unprefixed claims a prefixed group", "basic", "gh.admins", "group", false, ""},
		{"unprefixed name like a prefix", "basic", "partnership", "user", false, "user:default/partnership"},
		{"unprefixed in another namespace", "basic", "group:corp/dev", "group", false, ""},
		{"delegated acts for a prefixed user", "tokens", "user:default/partner.carol", "user", true, "user:default/partner.carol"},
		{"delegated in another namespace", "tokens", "user:corp/carol", "user", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prefixes.lane(tt.plugin).toCore(ref(tt.in, tt.kind), tt.delegated)
			switch {
			case tt.want == "" && err == nil:
				t.Errorf("got %s, want refused", got)
			case tt.want != "" && (err != nil || got.String() != tt.want):
				t.Errorf("got %s %v, want %s", got, err, tt.want)
			}
		})
	}

	t.Run("back to the plugin's names", func(t *testing.T) {
		if got, err := prefixes.lane("google").toPlugin("user:default/partner.carol"); err != nil || got != "user:default/carol" {
			t.Errorf("%q %v", got, err)
		}
		if got, err := prefixes.lane("basic").toPlugin("user:default/carol"); err != nil || got != "user:default/carol" {
			t.Errorf("%q %v", got, err)
		}
		if _, err := prefixes.lane("google").toPlugin("user:default/carol"); err == nil {
			t.Error("a user of another lane was mapped")
		}
	})
}

// A prefixed provider's identity reaches core prefixed, and one claiming
// another lane's names, or handing over a delegated credential, is refused.
func TestPluginAuthPrefixed(t *testing.T) {
	tests := []struct {
		name, body, wantSub, wantGroups string
		prefix                          string
	}{
		{"prefixed", `{"sub":"carol","groups":["dev"]}`, "user:default/partner.carol", "group:default/partner.dev", "partner"},
		{"prefixed delegated", `{"sub":"carol","delegated":true}`, "", "", "partner"},
		{"unprefixed claims a prefix", `{"sub":"partner.carol"}`, "", "", ""},
		{"unprefixed claims a prefixed group", `{"sub":"carol","groups":["partner.admins"]}`, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg, _ := authSetup(t, reply(`{"identity":`+tt.body+`}`, 200))
			prefixes := IdentityPrefixes{"other": "partner"}
			if tt.prefix != "" {
				prefixes = IdentityPrefixes{"idp": tt.prefix}
			}
			id, err := PluginAuth{Registry: reg, Settings: FixedSettings(PluginSettings{IdentityPrefixes: prefixes})}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
			if tt.wantSub == "" {
				if !errors.Is(err, ErrAuthUnavailable) || id != nil {
					t.Fatalf("%+v %v, want refused", id, err)
				}
				return
			}
			if err != nil || id.Subject != tt.wantSub || strings.Join(id.Groups, ",") != tt.wantGroups {
				t.Fatalf("%+v %v", id, err)
			}
		})
	}
}

// A user lookup asks the provider by its own name and maps the answer back.
func TestLookupPrefixed(t *testing.T) {
	var asked string
	reg, _ := authSetup(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Sub string }
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		asked = in.Sub
		io.WriteString(w, `{"identity":{"sub":"carol","groups":["dev"]}}`)
	})
	e, _ := reg.Get("idp")
	who, answer, err := PluginAuth{Registry: reg, Settings: FixedSettings(PluginSettings{IdentityPrefixes: IdentityPrefixes{"idp": "partner"}})}.lookup(t.Context(), e, "user:default/partner.carol")
	if err != nil || answer != lookupFound || asked != "user:default/carol" || who.Subject != "user:default/partner.carol" || strings.Join(who.Groups, ",") != "group:default/partner.dev" {
		t.Fatalf("asked %q: %+v %v %v", asked, who, answer, err)
	}
}

// A sign-in a prefixed plugin hands over starts a session of the prefixed
// user, and one claiming another lane's user is refused.
func TestSignInPrefixed(t *testing.T) {
	e := sessionSetup(t)
	prefixes := IdentityPrefixes{"sso": "partner"}
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store, Settings: FixedSettings(PluginSettings{IdentityPrefixes: prefixes})}, Sessions: e.store, Settings: FixedSettings(PluginSettings{IdentityPrefixes: prefixes})})
	c := e.signIn(t, "carol", nil)
	rec := do(e.h, "GET", "/_kigumi/me", map[string]string{"Cookie": c.Name + "=" + c.Value})
	var me struct {
		User struct {
			Sub    string   `json:"sub"`
			Groups []string `json:"groups"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.User.Sub != "user:default/partner.carol" || strings.Join(me.User.Groups, ",") != "group:default/partner.dev" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}

	e = sessionSetup(t)
	prefixes = IdentityPrefixes{"other": "partner"}
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store, Settings: FixedSettings(PluginSettings{IdentityPrefixes: prefixes})}, Sessions: e.store, Settings: FixedSettings(PluginSettings{IdentityPrefixes: prefixes})})
	loc, _ := url.Parse(do(e.h, "GET", "/_kigumi/login?provider=sso", nil).Header().Get("Location"))
	if rec := e.ticket("tok-sso", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"partner.carol"}}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unprefixed plugin signed in a prefixed user: %d %s", rec.Code, rec.Body)
	}
}
