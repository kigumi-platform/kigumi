package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/store"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

const (
	holdsPath = "/_kigumi/audit/holds"
	// holdRead lets a user see the legal holds; holdManage, also place
	// and release them.
	holdRead   = manifest.CoreAuditHoldRead
	holdManage = manifest.CoreAuditHoldManage
	// holdBodyMax bounds a hold's request.
	holdBodyMax = 16 << 10
)

func auditHolds(a *Audit) *audit.Holds {
	if a == nil {
		return nil
	}
	return a.Holds
}

// holdCaller is the user calling the holds API, and whether they may
// manage holds; ok is false once it answered.
func (s *server) holdCaller(w http.ResponseWriter, r *http.Request, manage bool) (*identity.Identity, bool, bool) {
	if s.holds == nil {
		writeError(w, http.StatusNotFound, "not_found", "the audit trail is off (audit.enabled), so there are no legal holds")
		return nil, false, false
	}
	if r.Method != http.MethodGet && !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "manage legal holds from this site")
		return nil, false, false
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return nil, false, false
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see legal holds")
		return nil, false, false
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return nil, false, false
	}
	if s.perms() == nil {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+holdRead+" or "+holdManage+" may see legal holds")
		return nil, false, false
	}
	may, err := s.granted(r.Context(), *id, holdManage)
	if err != nil {
		s.permissionFailed(w, err)
		return nil, false, false
	}
	switch {
	case manage && !may:
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+holdManage+" may place and release legal holds")
		return nil, false, false
	case !may:
		read, err := s.granted(r.Context(), *id, holdRead)
		if err != nil {
			s.permissionFailed(w, err)
			return nil, false, false
		}
		if !read {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+holdRead+" or "+holdManage+" may see legal holds")
			return nil, false, false
		}
	}
	return id, may, true
}

// handleHolds serves GET /_kigumi/audit/holds: every legal hold.
func (s *server) handleHolds(w http.ResponseWriter, r *http.Request) {
	_, may, ok := s.holdCaller(w, r, false)
	if !ok {
		return
	}
	items, err := s.holds.List()
	if err != nil {
		s.holdsFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "manage": may})
}

// holdsFailed answers a request that could not read or change holds: 503
// while the database is away.
func (s *server) holdsFailed(w http.ResponseWriter, err error) {
	if !errors.Is(err, store.ErrUnavailable) {
		s.log.Error("cannot read or change legal holds", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal error")
		return
	}
	s.log.Warn("cannot read or change legal holds", "error", err)
	writeError(w, http.StatusServiceUnavailable, "holds_unavailable", "legal holds can't be read or changed right now; try again shortly. Nothing is deleted meanwhile.")
}

// readHold decodes a hold request's body into v, answering when it cannot.
func readHold(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, holdBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the request is not a hold as the API describes it: "+err.Error())
		return false
	}
	return true
}

// handlePlaceHold serves POST /_kigumi/audit/holds.
func (s *server) handlePlaceHold(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.holdCaller(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Reason        string `json:"reason"`
		Actor         string `json:"actor"`
		Resource      string `json:"resource"`
		Type          string `json:"type"`
		CorrelationID string `json:"correlationId"`
		From          string `json:"from"`
		To            string `json:"to"`
		ReviewBy      string `json:"reviewBy"`
	}
	if !readHold(w, r, &req) {
		return
	}
	h := specaudit.Hold{Reason: req.Reason, Actor: req.Actor, Resource: req.Resource, Type: req.Type, CorrelationID: req.CorrelationID}
	for _, t := range []struct {
		name, v string
		dst     **time.Time
	}{{"from", req.From, &h.From}, {"to", req.To, &h.To}, {"reviewBy", req.ReviewBy, &h.ReviewBy}} {
		if t.v == "" {
			continue
		}
		v, err := specaudit.ParseHoldTime(t.v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", t.name+": "+err.Error())
			return
		}
		*t.dst = &v
	}
	placed, err := s.holds.Place(h, id.Subject)
	switch {
	case errors.Is(err, audit.ErrTooManyHolds):
		writeError(w, http.StatusConflict, "too_many_holds", err.Error())
		return
	case errors.Is(err, store.ErrUnavailable):
		s.holdsFailed(w, err)
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	noteAuditActor(r, nil, holdData(placed))
	writeJSON(w, http.StatusCreated, placed)
}

// handleReleaseHold serves POST /_kigumi/audit/holds/{id}/release.
func (s *server) handleReleaseHold(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.holdCaller(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !readHold(w, r, &req) {
		return
	}
	released, err := s.holds.Release(r.PathValue("id"), id.Subject, req.Reason)
	switch {
	case errors.Is(err, audit.ErrHoldNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	case errors.Is(err, store.ErrUnavailable):
		s.holdsFailed(w, err)
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	noteAuditActor(r, nil, map[string]any{"id": released.ID, "reason": released.ReleaseReason, "heldFor": released.Reason})
	writeJSON(w, http.StatusOK, released)
}

// holdData is what core.audit.hold.create says of hold h.
func holdData(h specaudit.Hold) map[string]any {
	d := map[string]any{"id": h.ID, "reason": h.Reason}
	for k, v := range map[string]string{"actor": h.Actor, "resource": h.Resource, "type": h.Type, "correlationId": h.CorrelationID} {
		if v != "" {
			d[k] = v
		}
	}
	for k, v := range map[string]*time.Time{"from": h.From, "to": h.To, "reviewBy": h.ReviewBy} {
		if v != nil {
			d[k] = v.Format(time.RFC3339)
		}
	}
	return d
}
