package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// ocsfSchema is an OCSF version's classes and objects as the OCSF schema
// server compiles them, profiles left out (testdata/ocsf/vendor.py).
type ocsfSchema struct {
	Version string
	Classes map[string]struct {
		UID         int `json:"uid"`
		Attributes  map[string]ocsfAttr
		Constraints map[string][]string
	}
	Objects map[string]struct {
		Attributes  map[string]ocsfAttr
		Constraints map[string][]string
	}
	Types map[string]string
}

type ocsfAttr struct {
	Type        string
	Requirement string
	IsArray     bool `json:"is_array"`
	Enum        []any
	ObjectType  string `json:"object_type"`
}

func loadOCSF(t *testing.T, version string) *ocsfSchema {
	t.Helper()
	b, err := os.ReadFile("testdata/ocsf/" + version + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var s ocsfSchema
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// check returns what is wrong with v, an object of attrs and constraints,
// at path.
func (s *ocsfSchema) check(path string, v any, attrs map[string]ocsfAttr, constraints map[string][]string) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return []string{path + ": not an object"}
	}
	var errs []string
	for name, a := range attrs {
		if _, ok := m[name]; !ok && a.Requirement == "required" {
			errs = append(errs, path+name+": required")
		}
	}
	for name, val := range m {
		a, ok := attrs[name]
		if !ok {
			errs = append(errs, path+name+": not an attribute here")
			continue
		}
		if a.IsArray {
			arr, ok := val.([]any)
			if !ok {
				errs = append(errs, path+name+": not an array")
				continue
			}
			for i, x := range arr {
				errs = append(errs, s.value(fmt.Sprintf("%s%s[%d]", path, name, i), x, a)...)
			}
			continue
		}
		errs = append(errs, s.value(path+name, val, a)...)
	}
	present := func(names []string) int {
		n := 0
		for _, k := range names {
			if _, ok := m[k]; ok {
				n++
			}
		}
		return n
	}
	if names := constraints["at_least_one"]; len(names) > 0 && present(names) == 0 {
		errs = append(errs, fmt.Sprintf("%s: needs one of %v", strings.TrimSuffix(path, "."), names))
	}
	if names := constraints["just_one"]; len(names) > 0 && present(names) != 1 {
		errs = append(errs, fmt.Sprintf("%s: needs just one of %v", strings.TrimSuffix(path, "."), names))
	}
	return errs
}

func (s *ocsfSchema) value(path string, v any, a ocsfAttr) []string {
	base := a.Type
	for s.Types[base] != "" && s.Types[base] != base {
		base = s.Types[base]
	}
	switch base {
	case "object_t":
		o, ok := s.Objects[a.ObjectType]
		if a.ObjectType == "object" || !ok {
			if _, isObj := v.(map[string]any); !isObj {
				return []string{path + ": not an object"}
			}
			return nil // free-form, such as unmapped
		}
		return s.check(path+".", v, o.Attributes, o.Constraints)
	case "string_t":
		if _, ok := v.(string); !ok {
			return []string{path + ": not a string"}
		}
	case "integer_t", "long_t", "timestamp_t", "port_t":
		f, ok := v.(float64)
		if !ok || f != float64(int64(f)) {
			return []string{path + ": not an integer"}
		}
		if len(a.Enum) > 0 && !slices.Contains(a.Enum, any(f)) {
			return []string{fmt.Sprintf("%s: %v is not one of %v", path, f, a.Enum)}
		}
	case "boolean_t":
		if _, ok := v.(bool); !ok {
			return []string{path + ": not a boolean"}
		}
	case "float_t":
		if _, ok := v.(float64); !ok {
			return []string{path + ": not a number"}
		}
	case "json_t":
	default:
		return []string{path + ": type " + a.Type + " not checked here"}
	}
	return nil
}

// validate returns what is wrong with an OCSF event in JSON.
func (s *ocsfSchema) validate(out []byte) []string {
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		return []string{err.Error()}
	}
	uid, _ := m["class_uid"].(float64)
	for _, c := range s.Classes {
		if c.UID == int(uid) {
			return s.check("", m, c.Attributes, c.Constraints)
		}
	}
	return []string{fmt.Sprintf("class %v is not in OCSF %s", uid, s.Version)}
}

// ocsfSamples are events of every class: as full as an event gets, and as
// bare, with no address, request or resource, written by core itself.
func ocsfSamples(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	prev := ""
	seal := func(name string, e *Event) {
		e.SchemaVersion, e.Time = SchemaVersion, at
		e.Emitter = Emitter{Name: "core", Instance: "kigumi-1", Seq: uint64(len(out) + 1)}
		if strings.HasSuffix(name, "/full") {
			e.Emitter.Reporter = "workflows"
		}
		raw, err := Seal(e, prev)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		prev, out[name] = e.Hash, raw
	}
	for _, class := range Classes {
		for _, outcome := range Outcomes {
			for _, activity := range Activities {
				full := &Event{ID: "01JFULL" + class + outcome + activity, Type: "x.y.z", Class: class, Outcome: outcome, Severity: "high",
					Activity: activity, CorrelationID: "run-7", Reason: "permission_denied",
					Actor: Actor{Type: "user", Sub: "user:default/alice", Groups: []string{"group:default/admins"}, Provider: "auth-oidc",
						Session: "sess-1", Credential: &Credential{Type: "token", ID: "tok-1"},
						Via:        []Hop{{Plugin: "catalog", Subject: "user:default/alice"}, {Plugin: "workflows"}},
						Withheld:   []string{"catalog.entity.discover"},
						Federation: &Federation{Issuer: "https://token.actions.githubusercontent.com", Subject: "repo:acme/app", JTI: "jti-1"}},
					Resource: &Resource{Type: "entity", Kind: "User", Namespace: "default", Name: "bob", Owner: "group:default/platform"},
					Source:   &Source{IP: "203.0.113.9", UserAgent: "Mozilla/5.0"},
					Request:  &Request{ID: "req-1", TraceID: "trace-1", Method: "POST", Route: "/runs/{id}", Status: 403, DurationMS: 12},
					Data:     map[string]any{"permission": "workflow.run.start"},
					Changes:  []Change{{Field: "spec.owner", From: "a", To: "b"}, {Field: "spec.secret", Redacted: true}, {Field: "spec.big", Truncated: true}}}
				seal(class+"/"+outcome+"/"+activity+"/full", full)
			}
		}
		seal(class+"/bare", &Event{ID: "01JBARE" + class, Type: "core.x", Class: class, Outcome: "success", Severity: "info",
			Actor: Actor{Type: "system", Sub: "core"}})
		seal(class+"/resource-id", &Event{ID: "01JRID" + class, Type: "core.y", Class: class, Outcome: "failure", Severity: "critical",
			Actor: Actor{Type: "anonymous"}, Resource: &Resource{Type: "session", ID: "sess-9"}, Source: &Source{UserAgent: "curl/8"}})
	}
	return out
}

// Every event, of every class, outcome and activity, full or bare, is a
// valid OCSF event of the version ToOCSF writes, and of the latest version
// too, as the schema server compiles them.
func TestToOCSFValid(t *testing.T) {
	samples := ocsfSamples(t)
	for _, version := range []string{OCSFVersion, "1.10.0"} {
		s := loadOCSF(t, version)
		for name, raw := range samples {
			out, err := ToOCSF(raw)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, e := range s.validate(out) {
				t.Errorf("OCSF %s, %s: %s", version, name, e)
			}
		}
	}
}

// The event kept under unmapped.kigumi is the event as it was written,
// byte for byte, < and & too: its hash still holds, so an OCSF copy can be
// checked as the log can. A native event is not taken for an OCSF one.
func TestToOCSFKeepsTheRecord(t *testing.T) {
	samples := ocsfSamples(t)
	samples["html"], _ = Seal(&Event{SchemaVersion: SchemaVersion, ID: "01JHTML", Time: time.Unix(1, 0).UTC(), Type: "a.b", Class: "api_activity",
		Outcome: "success", Severity: "info", Actor: Actor{Type: "system"}, Emitter: Emitter{Name: "core", Instance: "i", Seq: 1},
		Data: map[string]any{"q": "<script>&amp;"}}, "")
	for name, raw := range samples {
		out, _ := ToOCSF(raw)
		kept, ok := FromOCSF(out)
		if !ok || !bytes.Equal(kept, raw) {
			t.Errorf("%s: kept %s, want %s", name, kept, raw)
		}
		var e Event
		json.Unmarshal(raw, &e)
		if h, err := Hash(kept); err != nil || h != e.Hash {
			t.Errorf("%s: hash %s, want %s (%v)", name, h, e.Hash, err)
		}
		if _, ok := FromOCSF(raw); ok {
			t.Errorf("%s: a native event taken for OCSF", name)
		}
	}
}

// lookup finds an attribute by its dotted path, through arrays.
func lookup(v any, path string) bool {
	head, rest, more := strings.Cut(path, ".")
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, func(e any) bool { return lookup(e, path) })
	case map[string]any:
		next, ok := x[head]
		if !ok {
			return false
		}
		return !more || lookup(next, rest)
	}
	return false
}

// Each field of an event is written where OCSF says it is, in some class:
// the map the docs show is what ToOCSF does.
func TestOCSFMapTied(t *testing.T) {
	samples := ocsfSamples(t)
	for field, attr := range OCSF {
		found := false
		for _, raw := range samples {
			out, _ := ToOCSF(raw)
			var m map[string]any
			json.Unmarshal(out, &m)
			if lookup(m, attr) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s maps to %s, which no event written as OCSF holds", field, attr)
		}
	}
}

// Every class is mapped, to an OCSF class the vendored schemas hold. An
// event of a class this version does not know, from a newer core, or as
// bare as an event can be, is still a valid OCSF event: a sink never
// stops at one.
func TestOCSFClasses(t *testing.T) {
	s := loadOCSF(t, OCSFVersion)
	for _, class := range Classes {
		if _, ok := ocsfClasses[class]; !ok {
			t.Errorf("%s: not mapped", class)
		}
		uid, name := OCSFClass(class)
		ok := false
		for _, c := range s.Classes {
			ok = ok || c.UID == uid
		}
		if !ok || name == "" {
			t.Errorf("%s: OCSF class %d %q not vendored", class, uid, name)
		}
	}
	for _, raw := range []string{
		`{"schemaVersion":1,"id":"x","time":"2026-01-01T00:00:00Z","type":"a.b","class":"threat_detection","outcome":"blocked","severity":"severe","activity":"quarantine","actor":{"type":"robot"},"emitter":{"name":"core","instance":"i","seq":1}}`,
		`{"id":"x","time":"2026-01-01T00:00:00Z","type":"a.b","emitter":{"instance":"i","seq":1}}`,
	} {
		out, err := ToOCSF([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range s.validate(out) {
			t.Errorf("%s: %s", raw, e)
		}
	}
	if _, err := ToOCSF([]byte("not json")); err == nil {
		t.Error("not an event was written")
	}
}
