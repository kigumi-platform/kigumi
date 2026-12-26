package server

import (
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

const (
	userActivityPath = "/_kigumi/users/activity"
	maxActivityUsers = 200
)

// userActivity is when core last knew a user active, for plugins that show
// when a user's delegated credentials, such as API tokens, stop.
type userActivity struct {
	User string `json:"user"`
	// LastActive is their latest signed-in request, or their auth
	// provider's latest confirmation of them (auth.v1 user).
	LastActive time.Time `json:"lastActive"`
	// Until is when their delegated credentials stop unless they are
	// active or confirmed again; absent when
	// auth.credentials.ownerMaxIdle is 0.
	Until *time.Time `json:"until,omitempty"`
}

// handleUserActivity serves GET /_kigumi/users/activity?user=<ref>... to
// plugins: when core last knew each user active (signed in, or confirmed
// by their auth provider). Users core does not know are left out: their
// delegated credentials do not work until they sign in.
func (s *server) handleUserActivity(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	users := r.URL.Query()["user"]
	if len(users) == 0 || len(users) > maxActivityUsers {
		writeError(w, http.StatusBadRequest, "bad_request", "name 1 to 200 users with user=<ref>")
		return
	}
	items := []userActivity{}
	if s.sessions == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	seen := map[string]bool{}
	for _, raw := range users {
		ref, err := entityref.Parse(raw, "user")
		if err != nil || ref.Kind != "user" {
			writeError(w, http.StatusBadRequest, "bad_request", "user "+raw+" is not a user ref")
			return
		}
		sub := ref.String()
		if seen[sub] {
			continue
		}
		seen[sub] = true
		u, ok, err := s.sessions.User(sub)
		if err != nil {
			s.sessionsFailed(w, nil, "read when a user was active", err)
			return
		}
		if !ok {
			continue
		}
		a := userActivity{User: sub, LastActive: u.Seen.UTC()}
		if s.ownerMaxIdle > 0 {
			until := a.LastActive.Add(s.ownerMaxIdle)
			a.Until = &until
		}
		items = append(items, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
