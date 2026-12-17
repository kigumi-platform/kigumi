package audit

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func event(seq uint64) *Event {
	return &Event{
		SchemaVersion: SchemaVersion,
		ID:            "01JF5Q8Z3X0000000000000000"[:24] + string(rune('A'+seq%20)) + "0",
		Time:          time.Date(2026, 12, 13, 9, 30, 0, 123000000, time.FixedZone("JST", 9*3600)),
		Type:          "workflow.run.start",
		Class:         "api_activity",
		Outcome:       "success",
		Severity:      "low",
		Actor: Actor{
			Type: "user", Sub: "user:default/alice", Groups: []string{"group:default/platform"},
			Provider: "auth-basic", Session: "3f2a", Credential: &Credential{Type: "session"},
			Via: []Hop{{Plugin: "workflows", Subject: "plugin:default/workflows"}, {Plugin: "workflow-dagu"}},
		},
		Resource: &Resource{Type: "entity", Kind: "Workflow", Namespace: "default", Name: "deploy"},
		Source:   &Source{IP: "192.0.2.0", UserAgent: "Mozilla/5.0"},
		Request:  &Request{ID: "r1", TraceID: strings.Repeat("ab", 16), Method: "POST", Route: "/_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs"},
		Emitter:  Emitter{Name: "core", Instance: "kigumi-0", Seq: seq},
		Data:     map[string]any{"runId": "run-1", "note": "line\nbreak \"quoted\" <tag> é  "},
	}
}

func chain(t *testing.T, n int) [][]byte {
	t.Helper()
	var out [][]byte
	prev := ""
	for i := 1; i <= n; i++ {
		e := event(uint64(i))
		raw, err := Seal(e, prev)
		if err != nil {
			t.Fatal(err)
		}
		prev = e.Hash
		out = append(out, raw)
	}
	return out
}

func TestSealedEventsMatchTheSchema(t *testing.T) {
	for _, raw := range chain(t, 3) {
		if err := Validate(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	var e map[string]any
	_ = json.Unmarshal(chain(t, 1)[0], &e)
	if e["time"] != "2026-12-13T00:30:00.123Z" {
		t.Errorf("time %v, want UTC", e["time"])
	}
	for _, bad := range []func(map[string]any){
		func(e map[string]any) { e["secret"] = "x" },
		func(e map[string]any) { e["outcome"] = "maybe" },
		func(e map[string]any) { e["hash"] = "abc" },
		func(e map[string]any) { e["actor"].(map[string]any)["token"] = "x" },
		func(e map[string]any) { e["emitter"].(map[string]any)["seq"] = 0 },
		func(e map[string]any) { e["request"].(map[string]any)["traceId"] = "XYZ" },
	} {
		var e map[string]any
		_ = json.Unmarshal(chain(t, 1)[0], &e)
		bad(e)
		raw, _ := json.Marshal(e)
		if Validate(raw) == nil {
			t.Errorf("%s: valid", raw)
		}
	}
}

func TestChain(t *testing.T) {
	good := chain(t, 4)
	var c Chain
	for _, raw := range good {
		if err := c.Add(raw); err != nil {
			t.Fatal(err)
		}
	}

	check1 := func(t *testing.T, name string, events [][]byte, want string, once bool) {
		t.Helper()
		var c Chain
		var got []string
		for _, raw := range events {
			if err := c.Add(raw); err != nil {
				got = append(got, err.Error())
			}
		}
		if len(got) == 0 || once && len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%s: %q, want a first problem with %q", name, got, want)
		}
	}
	check := func(name string, events [][]byte, want string) {
		t.Helper()
		check1(t, name, events, want, true)
	}
	edited := slices.Clone(good)
	edited[1] = bytes.Replace(edited[1], []byte(`"success"`), []byte(`"denied"`), 1)
	check("edited", edited, "it was changed")
	check("removed", [][]byte{good[0], good[2], good[3]}, "seq 3 follows 1")
	check1(t, "swapped", [][]byte{good[0], good[2], good[1], good[3]}, "seq 3 follows 1", false)

	// Recomputing the hash of an edited event still breaks the next link.
	var e map[string]any
	_ = json.Unmarshal(good[1], &e)
	e["outcome"] = "denied"
	raw, _ := json.Marshal(e)
	h, _ := Hash(raw)
	e["hash"] = h
	forged, _ := json.Marshal(e)
	check("forged", [][]byte{good[0], forged, good[2]}, "previous hash")

	// Two emitters interleaved are two chains.
	other := chain(t, 2)
	for i := range other {
		other[i] = bytes.Replace(other[i], []byte(`"kigumi-0"`), []byte(`"kigumi-1"`), 1)
		var e map[string]any
		_ = json.Unmarshal(other[i], &e)
		if i > 0 {
			var p map[string]any
			_ = json.Unmarshal(other[i-1], &p)
			e["prevHash"] = p["hash"]
		}
		raw, _ := json.Marshal(e)
		e["hash"], _ = Hash(raw)
		other[i], _ = json.Marshal(e)
	}
	c = Chain{}
	for _, raw := range [][]byte{good[0], other[0], good[1], other[1]} {
		if err := c.Add(raw); err != nil {
			t.Errorf("interleaved: %v", err)
		}
	}
}

// Hash covers fields a later version adds, which this package does not
// know, so an older verifier still sees them changed.
func TestHashCoversUnknownFields(t *testing.T) {
	a, _ := Hash([]byte(`{"id":"x","later":{"b":1,"a":"é"},"hash":"h"}`))
	b, _ := Hash([]byte(`{ "later": {"a":"é","b":1}, "id":"x" }`))
	c, _ := Hash([]byte(`{"id":"x","later":{"b":2,"a":"é"}}`))
	if a != b || a == c {
		t.Errorf("hashes %s %s %s: want the first two equal and the third not", a, b, c)
	}
	if _, err := Hash([]byte(`{"n":1.5}`)); err == nil {
		t.Error("a fraction: no error")
	}
}

// canonical writes RFC 8785's own examples of strings as it does.
func TestCanonicalStrings(t *testing.T) {
	for in, want := range map[string]string{
		"€$\u000f\nA'B\"\\\\\"/": `"€$\u000f\nA'B\"\\\\\"/"`,
		"<>& ":                   "\"<>& \"",
	} {
		var b bytes.Buffer
		if err := canonical(&b, in); err != nil || b.String() != want {
			t.Errorf("canonical(%q) = %s, %v; want %s", in, b.String(), err, want)
		}
	}
}

// Every field of an event, as its JSON names it, is in the schema with a
// description and maps to an OCSF attribute, and nothing else is.
func TestFieldsSchemaAndOCSFAgree(t *testing.T) {
	var fields []string
	var walk func(prefix string, t reflect.Type)
	walk = func(prefix string, typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ == reflect.TypeOf(time.Time{}) {
			return
		}
		for f := range typ.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			path := strings.TrimPrefix(prefix+"."+name, ".")
			fields = append(fields, path)
			walk(path, f.Type)
		}
	}
	walk("", reflect.TypeOf(Event{}))

	var schema map[string]any
	if err := json.Unmarshal(Schema, &schema); err != nil {
		t.Fatal(err)
	}
	var inSchema []string
	var props func(prefix string, s map[string]any)
	props = func(prefix string, s map[string]any) {
		if items, ok := s["items"].(map[string]any); ok {
			s = items
		}
		p, _ := s["properties"].(map[string]any)
		for name, v := range p {
			path := strings.TrimPrefix(prefix+"."+name, ".")
			inSchema = append(inSchema, path)
			if d, _ := v.(map[string]any)["description"].(string); d == "" {
				t.Errorf("%s: no description in the schema; docs/audit-events.md shows it", path)
			}
			if name != "data" {
				props(path, v.(map[string]any))
			}
		}
	}
	props("", schema)

	slices.Sort(fields)
	slices.Sort(inSchema)
	if !slices.Equal(fields, inSchema) {
		t.Errorf("Event's fields and the schema's differ:\n go:     %v\n schema: %v", fields, inSchema)
	}
	for _, f := range fields {
		if OCSF[f] == "" {
			t.Errorf("%s: no OCSF attribute", f)
		}
	}
	for f := range OCSF {
		if !slices.Contains(fields, f) {
			t.Errorf("OCSF maps %s, which an event does not have", f)
		}
	}

	enums := map[string][]string{
		"class": Classes, "outcome": Outcomes, "severity": Severities, "activity": Activities,
		"actor.type": ActorTypes, "actor.credential.type": CredentialTypes,
	}
	for path, want := range enums {
		s := schema
		for _, p := range strings.Split(path, ".") {
			s = s["properties"].(map[string]any)[p].(map[string]any)
		}
		var got []string
		for _, v := range s["enum"].([]any) {
			got = append(got, v.(string))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: schema says %v, Go %v", path, got, want)
		}
	}
}

var updatePublished = flag.Bool("update-published", false, "write testdata/event.schema.published.json from event.schema.json")

// The event's shape only grows: every field of the schema as published is
// still there with its type, its enums keep their values, and no field of
// it became required, so a reader of an older event, or of an older
// reader's, still works. Publishing a new field refreshes the snapshot with
// go test -run TestSchemaOnlyGrows -update-published.
func TestSchemaOnlyGrows(t *testing.T) {
	const snapshot = "testdata/event.schema.published.json"
	if *updatePublished {
		if err := os.WriteFile(snapshot, Schema, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var was, is map[string]any
	if err := json.Unmarshal(old, &was); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(Schema, &is); err != nil {
		t.Fatal(err)
	}
	for _, p := range shrunk("", was, is) {
		t.Error(p)
	}
	if !bytes.Equal(old, Schema) {
		t.Errorf("the schema grew since its snapshot: if that is meant, run go test -run TestSchemaOnlyGrows -update-published")
	}
}

// shrunk is how is lost what was had: fields, their types, enum values, or
// fields made required.
func shrunk(at string, was, is map[string]any) []string {
	var out []string
	for _, k := range []string{"type", "const", "$ref", "format"} {
		if !reflect.DeepEqual(was[k], is[k]) {
			out = append(out, fmt.Sprintf("%s: %s was %v, is %v", at, k, was[k], is[k]))
		}
	}
	if e, ok := was["enum"].([]any); ok {
		now, _ := is["enum"].([]any)
		for _, v := range e {
			if !slices.Contains(now, v) {
				out = append(out, fmt.Sprintf("%s: enum lost %v", at, v))
			}
		}
	}
	wasReq, _ := was["required"].([]any)
	isReq, _ := is["required"].([]any)
	for _, r := range isReq {
		if !slices.Contains(wasReq, r) {
			out = append(out, fmt.Sprintf("%s: %v became required", at, r))
		}
	}
	for _, key := range []string{"properties", "$defs"} {
		wp, _ := was[key].(map[string]any)
		ip, _ := is[key].(map[string]any)
		for k, v := range wp {
			now, ok := ip[k].(map[string]any)
			if !ok {
				out = append(out, fmt.Sprintf("%s.%s: removed", at, k))
				continue
			}
			out = append(out, shrunk(at+"."+k, v.(map[string]any), now)...)
		}
	}
	if wi, ok := was["items"].(map[string]any); ok {
		ii, _ := is["items"].(map[string]any)
		out = append(out, shrunk(at+"[]", wi, ii)...)
	}
	return out
}

// shrunk catches what it is for.
func TestShrunk(t *testing.T) {
	var base map[string]any
	if err := json.Unmarshal(Schema, &base); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"removed": func(s map[string]any) { delete(s["properties"].(map[string]any), "reason") },
		"retyped": func(s map[string]any) {
			s["properties"].(map[string]any)["request"].(map[string]any)["properties"].(map[string]any)["status"].(map[string]any)["type"] = "string"
		},
		"enum": func(s map[string]any) {
			s["properties"].(map[string]any)["outcome"].(map[string]any)["enum"] = []any{"success"}
		},
		"required": func(s map[string]any) { s["required"] = append(s["required"].([]any), "reason") },
	} {
		var is map[string]any
		_ = json.Unmarshal(Schema, &is)
		change(is)
		if len(shrunk("", base, is)) == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
}

// CorrelationID is the schema's pattern for correlationId.
func TestCorrelationIDPattern(t *testing.T) {
	var doc struct {
		Properties map[string]struct {
			Pattern string `json:"pattern"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Schema, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Properties["correlationId"].Pattern; got != CorrelationID.String() {
		t.Errorf("schema %q, CorrelationID %q", got, CorrelationID)
	}
}
