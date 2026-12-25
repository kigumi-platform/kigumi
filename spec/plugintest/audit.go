package plugintest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

const auditPath = "/_kigumi/audit"

// AuditEvent is an event the plugin reported to the fake core (POST
// /_kigumi/audit), as it sent it.
type AuditEvent struct {
	Type      string            `json:"type"`
	Outcome   string            `json:"outcome"`
	Reason    string            `json:"reason"`
	Severity  string            `json:"severity"`
	Identity  string            `json:"identity"`
	RequestID string            `json:"requestId"`
	Actor     map[string]any    `json:"actor"`
	Resource  map[string]string `json:"resource"`
	Data      map[string]any    `json:"data"`
	// Changes, CorrelationID, Status and DurationMS are as core takes
	// them: what changed, the action the event is part of, and the
	// request's answer.
	Changes       []audit.Change `json:"changes"`
	CorrelationID string         `json:"correlationId"`
	Status        int            `json:"status"`
	DurationMS    int64          `json:"durationMs"`
}

// AuditEvents are the events the plugin reported through Core so far,
// oldest first, for tests to check what it recorded.
func (s *Suite) AuditEvents() []AuditEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reported)
}

// AuditStatus makes Core answer the plugin's audit events with code, such
// as 503 for a trail that cannot take them, until it is set back to 200;
// only events answered 200 count as reported.
func (s *Suite) AuditStatus(code int) {
	s.mu.Lock()
	s.auditStatus = code
	s.mu.Unlock()
}

// serveAudit answers POST /_kigumi/audit as core does, keeping the events.
func (s *Suite) serveAudit(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the plugin ended the call, as when it stops: core records nothing, and it sends them again
	}
	var in struct {
		Events []AuditEvent `json:"events"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	w.Header().Set("Content-Type", "application/json")
	if err := dec.Decode(&in); err != nil || len(in.Events) == 0 || len(in.Events) > 100 {
		s.fail(fmt.Sprintf("POST %s: not a batch of 1 to 100 events core takes: %v", auditPath, err))
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":"bad_request","message":"malformed"}}`)
		return
	}
	s.mu.Lock()
	code := s.auditStatus
	if code == 0 || code == http.StatusOK {
		code = http.StatusOK
		s.reported = append(s.reported, in.Events...)
	}
	s.mu.Unlock()
	w.WriteHeader(code)
	if code == http.StatusOK {
		fmt.Fprintf(w, `{"recorded":%d}`, len(in.Events))
		return
	}
	fmt.Fprint(w, `{"error":{"code":"audit_unavailable","message":"the audit trail cannot record events now"}}`)
}

// noteAudited records that the plugin served an operation whose provider
// reports its audit event (x-kigumi-audit, emitter provider), with a 2xx.
func (s *Suite) noteAudited(capability, method, path string, code int) {
	if code < 200 || code > 299 {
		return
	}
	for _, a := range spec.OperationAudits() {
		if a.Owner == capability && a.Method == method && a.Path == path && a.Emitter == "provider" {
			s.mu.Lock()
			s.audited[a.Type] = capability + ": " + method + " " + path
			s.mu.Unlock()
		}
	}
}

// noteAuditTypes keeps the audit types manifest declares: tests may fetch
// manifests of the plugin under other names. s.mu is held.
func (s *Suite) noteAuditTypes(manifest []byte) {
	var m struct {
		Audit struct {
			Types []spec.AuditType `json:"types"`
		} `json:"audit"`
	}
	_ = json.Unmarshal(manifest, &m)
	for _, t := range m.Audit.Types {
		s.auditTypes[t.Type] = t
	}
}

// auditProblems are what is wrong with the events the plugin reported, by
// the manifests tests fetched, and the operations it served whose events
// it did not report.
func (s *Suite) auditProblems() []string {
	s.mu.Lock()
	reported, audited, core, manifest, readme := slices.Clone(s.reported), s.audited, s.core, s.manifest, s.readme
	declared := maps.Clone(s.auditTypes)
	s.mu.Unlock()
	var out []string
	var m struct {
		Audit struct {
			Types []spec.AuditType `json:"types"`
		} `json:"audit"`
	}
	_ = json.Unmarshal(manifest, &m)
	if readme != "" && len(m.Audit.Types) > 0 {
		b, err := os.ReadFile(readme)
		if err != nil {
			out = append(out, "audit: "+err.Error())
		}
		for _, t := range m.Audit.Types {
			// A plugin's types are after its name, which a test may change:
			// the README names them after its usual one.
			_, rest, _ := strings.Cut(t.Type, ".")
			if err == nil && !regexp.MustCompile("`[a-z][a-z0-9-]*\\."+regexp.QuoteMeta(rest)+"`").Match(b) {
				out = append(out, "audit: "+readme+" does not document the audit type `"+t.Type+"`")
			}
		}
	}
	typeOf := func(t string) (spec.AuditType, bool) {
		if d, ok := declared[t]; ok {
			return d, true
		}
		c, ok := spec.ContractAuditType(t)
		return c, ok && slices.Contains(s.provides, c.Owner)
	}
	seen := map[string]bool{}
	for _, e := range reported {
		seen[e.Type] = true
		t, ok := typeOf(e.Type)
		switch {
		case !ok && manifest == nil && !contractType(e.Type):
			// Its own types are in the manifest no test fetched.
		case !ok:
			out = append(out, fmt.Sprintf("audit: reported %s, which is neither the manifest's (audit.types) nor a provided capability's", e.Type))
		default:
			if !slices.Contains(audit.Outcomes, e.Outcome) {
				out = append(out, fmt.Sprintf("audit: %s: outcome %q", e.Type, e.Outcome))
			}
			if err := checkAuditData(t, e.Data); err != nil {
				out = append(out, fmt.Sprintf("audit: %s: %v", e.Type, err))
			}
			if _, err := t.FitChanges(e.Changes); err != nil {
				out = append(out, fmt.Sprintf("audit: %s: %v", e.Type, err))
			}
			if e.CorrelationID != "" && !audit.CorrelationID.MatchString(e.CorrelationID) {
				out = append(out, fmt.Sprintf("audit: %s: correlationId %q is not one core takes", e.Type, e.CorrelationID))
			}
		}
	}
	for typ, op := range audited {
		switch {
		case !core:
			out = append(out, op+": its provider reports audit events (x-kigumi-audit, emitter provider): wrap the fake core the tests run against with Core, so the suite sees them")
		case !seen[typ]:
			out = append(out, fmt.Sprintf("%s answered 2xx but the plugin reported no %s audit event (x-kigumi-audit, emitter provider)", op, typ))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func checkAuditData(t spec.AuditType, data map[string]any) error {
	if t.Schema == nil {
		if len(data) > 0 {
			return fmt.Errorf("the type holds no data")
		}
		return nil
	}
	raw, _ := json.Marshal(t.Schema)
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:audit", doc); err != nil {
		return err
	}
	sch, err := c.Compile("urn:audit")
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	b, _ := json.Marshal(data)
	v, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err := sch.Validate(v); err != nil {
		return fmt.Errorf("data: %v", err)
	}
	return nil
}

func contractType(t string) bool {
	_, ok := spec.ContractAuditType(t)
	return ok
}
