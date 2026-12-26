package server

import (
	"encoding/json"
	"net/http"
	"slices"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	kspec "kigumi.sadman.xyz/kigumi/spec"
)

const (
	myPreferencesPath    = "/_kigumi/me/preferences"
	userPreferencesPath  = "/_kigumi/users/preferences"
	maxPreferencesBody   = 4 << 10
	maxPreferencesUsers  = 200
	preferencesNotKeptMs = "preferences need core to keep sessions"
)

// preferences are what a person chose for themselves; the zero value is
// none chosen.
type preferences struct {
	// Timezone is an IANA zone: pages show times in it, and plugins write
	// what they send the person in it.
	Timezone string `json:"timezone,omitempty"`
	// Theme is the theme pages show in, "light" or "dark"; absent follows
	// the person's device. Only pages use it: plugins are not told it.
	Theme string `json:"theme,omitempty"`
}

// themes are the themes a person can choose; none follows their device.
var themes = []string{"light", "dark"}

// myPreferences answers the caller's preferences for /_kigumi/me: nil for
// guests and when core keeps no users.
func (s *server) myPreferences(sub string, guest bool) *preferences {
	if guest || s.sessions == nil {
		return nil
	}
	u, _, err := s.sessions.User(sub)
	if err != nil {
		return nil // the page then follows the device
	}
	return &preferences{Timezone: u.Timezone, Theme: u.Theme}
}

// handlePutMyPreferences serves PUT /_kigumi/me/preferences: the caller
// sets their own preferences, from this site's pages only.
func (s *server) handlePutMyPreferences(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "change preferences from this site")
		return
	}
	if s.sessions == nil {
		writeError(w, http.StatusNotFound, "not_found", preferencesNotKeptMs)
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your preferences")
		return
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return
	}
	var req preferences
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPreferencesBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be JSON preferences: "+err.Error())
		return
	}
	if req.Timezone != "" {
		if err := kspec.CheckTimezone(req.Timezone); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "timezone: "+err.Error())
			return
		}
	}
	if req.Theme != "" && !slices.Contains(themes, req.Theme) {
		writeError(w, http.StatusBadRequest, "bad_request", "theme: must be light or dark, or left out to follow the device")
		return
	}
	known, err := s.sessions.SetPreferences(id.Subject, req.Timezone, req.Theme)
	if err != nil {
		s.sessionsFailed(w, nil, "save preferences", err)
		return
	}
	if !known {
		// Core learns of a user at their first signed-in request; a caller
		// it does not know, such as one with only an API token, signs in.
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your preferences")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"user": id.Subject, "preferences": req})
}

// handleUserPreferences serves GET /_kigumi/users/preferences?user=<ref>...
// to plugins: the preferences each user set that plugins need, the zone to
// write their notifications in. Users with none, or unknown, are left out.
// The theme is for pages only and is not told.
func (s *server) handleUserPreferences(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	users := r.URL.Query()["user"]
	if len(users) == 0 || len(users) > maxPreferencesUsers {
		writeError(w, http.StatusBadRequest, "bad_request", "name 1 to 200 users with user=<ref>")
		return
	}
	type item struct {
		User        string      `json:"user"`
		Preferences preferences `json:"preferences"`
	}
	items := []item{}
	seen := map[string]bool{}
	for _, raw := range users {
		ref, err := entityref.Parse(raw, "user")
		if err != nil || ref.Kind != "user" {
			writeError(w, http.StatusBadRequest, "bad_request", "user "+raw+" is not a user ref")
			return
		}
		sub := ref.String()
		if seen[sub] || s.sessions == nil {
			continue
		}
		seen[sub] = true
		u, ok, err := s.sessions.User(sub)
		if err != nil {
			s.sessionsFailed(w, nil, "read preferences", err)
			return
		}
		if ok && u.Timezone != "" {
			items = append(items, item{User: sub, Preferences: preferences{Timezone: u.Timezone}})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
