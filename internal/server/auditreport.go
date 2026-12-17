package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

const (
	auditReportPath = "/_kigumi/audit"
	// maxAuditReport bounds a plugin's batch, and maxAuditReportBody its
	// body.
	maxAuditReport     = 100
	maxAuditReportBody = 1 << 20
	// auditIdentityGrace is how long after an identity expired a plugin
	// may still name it as the actor, for events it sends in a batch
	// after the request.
	auditIdentityGrace = 10 * time.Minute
)

// auditReportRate is each plugin's rate of events it reports.
var auditReportRate = Rate{PerMinute: 600, Burst: 600}

// reportedEvent is one event a plugin reports.
type reportedEvent struct {
	Type        string              `json:"type"`
	Outcome     string              `json:"outcome"`
	Reason      string              `json:"reason"`
	Severity    string              `json:"severity"`
	Identity    string              `json:"identity"`
	Actor       *reportedActor      `json:"actor"`
	RequestID   string              `json:"requestId"`
	TraceParent string              `json:"traceparent"`
	Resource    *specaudit.Resource `json:"resource"`
	Data        map[string]any      `json:"data"`
	// Changes, CorrelationID, Status and DurationMS are as the event's
	// changes, correlationId, request.status and request.durationMs.
	Changes       []specaudit.Change `json:"changes"`
	CorrelationID string             `json:"correlationId"`
	Status        int                `json:"status"`
	DurationMS    int64              `json:"durationMs"`
}

// reportedActor is who acted, as a trust-root plugin says.
type reportedActor struct {
	Type       string                `json:"type"`
	Sub        string                `json:"sub"`
	Credential *specaudit.Credential `json:"credential"`
	Federation *specaudit.Federation `json:"federation"`
}

// handleAuditReport serves POST /_kigumi/audit: a plugin, with its token,
// records events of the types it may in the audit trail, all or none.
func (s *server) handleAuditReport(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	var in struct {
		Events []reportedEvent `json:"events"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAuditReportBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the body is at most %d bytes", maxAuditReportBody))
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if len(in.Events) == 0 || len(in.Events) > maxAuditReport {
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events: 1 to %d", maxAuditReport))
		return
	}
	now := time.Now()
	recs := make([]audit.Record, len(in.Events))
	for i, e := range in.Events {
		t, ok := caller.Manifest.AuditType(e.Type)
		if !ok {
			writeError(w, http.StatusForbidden, "audit_type_not_declared",
				fmt.Sprintf("events[%d]: plugin %s may not record %q: declare it in its manifest (audit.types) or provide the capability whose contract does", i, caller.Name, e.Type))
			return
		}
		var id *identity.Identity
		if e.Identity != "" {
			got, err := s.signer.VerifyFor(e.Identity, caller.Name, now)
			if err != nil {
				got, err = s.signer.VerifyFor(e.Identity, caller.Name, now.Add(-auditIdentityGrace))
			}
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_identity", fmt.Sprintf("events[%d]: identity is not one core signed for %s lately", i, caller.Name))
				return
			}
			id = &got
		}
		actor := actorOf(id, caller.Name)
		if a := e.Actor; a != nil {
			switch {
			case !s.trustRoot(caller.Name):
				writeError(w, http.StatusForbidden, "actor_not_allowed",
					fmt.Sprintf("events[%d]: only a plugin core trusts to authenticate or decide permissions may name the actor; pass identity", i))
				return
			case e.Identity != "":
				writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events[%d]: identity or actor, not both", i))
				return
			case (a.Sub == "") != (a.Type == "anonymous"):
				writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events[%d]: actor.sub names who acted, unless they are anonymous", i))
				return
			}
			actor = specaudit.Actor{Type: a.Type, Sub: a.Sub, Credential: a.Credential, Federation: a.Federation,
				Via: []specaudit.Hop{{Plugin: caller.Name, Subject: pluginSubject(caller.Name)}}}
		}
		rec := audit.Record{Type: e.Type, Outcome: e.Outcome, Reason: e.Reason, Severity: e.Severity, Actor: actor,
			Resource: e.Resource, Data: e.Data, Changes: e.Changes, CorrelationID: e.CorrelationID, Declared: &t, Reporter: caller.Name}
		if e.Status != 0 && (e.Status < 100 || e.Status > 599) || e.DurationMS < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events[%d]: status is an HTTP status and durationMs not negative", i))
			return
		}
		if e.RequestID != "" || e.TraceParent != "" || e.Status != 0 || e.DurationMS != 0 {
			rec.Request = &specaudit.Request{ID: clip(e.RequestID), Status: e.Status, DurationMS: e.DurationMS}
			if traceParent.MatchString(e.TraceParent) {
				rec.Request.TraceID = e.TraceParent[3:35]
			}
		}
		if s.audit != nil {
			if err := s.audit.Log.Check(rec); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events[%d]: %v", i, err))
				return
			}
		}
		recs[i] = rec
	}
	if s.audit == nil {
		writeJSON(w, http.StatusOK, map[string]int{"recorded": 0})
		return
	}
	if retry, _ := s.auditReports.takeN(caller.Name, len(recs)); retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds()+0.999)))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "the plugin reports audit events faster than 600 a minute")
		return
	}
	if err := s.audit.Log.Ready(); err != nil {
		s.log.Error("audit log cannot take a plugin's events", "plugin", caller.Name, "error", err)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail cannot record events now; try again later")
		return
	}
	if err := s.audit.Log.WriteAll(r.Context(), recs...); err != nil {
		s.log.Error("audit events of a plugin not recorded", "plugin", caller.Name, "error", err)
		writeError(w, http.StatusServiceUnavailable, "audit_unavailable", "the audit trail cannot record events now; try again later")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"recorded": len(recs)})
}
