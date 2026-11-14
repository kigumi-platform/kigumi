// Package catalog holds the contract of catalog entities as JSON Schemas:
// entity.yml for the document every kind shares and kinds/<kind>.yml for
// each built-in kind's spec. They say what a catalog file may hold, for
// catalog.v1 providers, the plugins that read entities and the tools that
// check files before they reach a catalog.
package catalog

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"
)

// FS holds entity.yml and kinds/<kind>.yml.
//
//go:embed entity.yml kinds/*.yml
var FS embed.FS

// base is where the schemas' $ids live; entity.yml refers to the kinds
// relative to it.
const base = "https://kigumi.sadman.xyz/schemas/catalog/"

// EntityURL is the $id of entity.yml.
const EntityURL = base + "entity.yml"

// Schema checks entity documents.
type Schema struct{ s *jsonschema.Schema }

// Compile compiles the Bundle, so what checks entities here is what an
// editor given the bundle checks.
func Compile() (*Schema, error) {
	b, err := Bundle("")
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	if err := c.AddResource(EntityURL, doc); err != nil {
		return nil, err
	}
	s, err := c.Compile(EntityURL)
	if err != nil {
		return nil, err
	}
	return &Schema{s}, nil
}

// Bundle is the entity schema as one JSON document, for editors and any
// tool that wants a single file: entity.yml with each kind's schema under
// $defs, as the kind is named (#/$defs/Component), and every $ref local.
// With kind, a built-in kind in any letter case, it is the schema of that
// kind's entities only: kind fixed to it and the other kinds left out.
func Bundle(kind string) ([]byte, error) {
	only := ""
	if kind != "" {
		k, ok := KindOf(kind)
		if !ok {
			return nil, fmt.Errorf("unknown kind %q: want one of %s", kind, strings.Join(Kinds, ", "))
		}
		only = k
	}
	entity, err := schemaMap("entity.yml")
	if err != nil {
		return nil, err
	}
	delete(entity, "$id")
	// entity.yml names each kind's schema by its file.
	var bad []string
	refs(entity, func(ref string) string {
		name, ok := strings.CutPrefix(ref, "kinds/")
		if !ok {
			return ref
		}
		kind, known := KindOf(strings.TrimSuffix(name, ".yml"))
		if !known {
			bad = append(bad, ref)
		}
		return "#/$defs/" + kind
	})
	defs, _ := entity["$defs"].(map[string]any)
	for _, k := range Kinds {
		s, err := schemaMap("kinds/" + strings.ToLower(k) + ".yml")
		if err != nil {
			return nil, err
		}
		delete(s, "$schema")
		delete(s, "$id")
		// A kind's refs are to entity.yml's $defs or to its own.
		refs(s, func(ref string) string {
			if after, ok := strings.CutPrefix(ref, "../entity.yml#"); ok {
				return "#" + after
			}
			if after, ok := strings.CutPrefix(ref, "#/"); ok {
				return "#/$defs/" + k + "/" + after
			}
			return ref
		})
		if _, taken := defs[k]; taken {
			return nil, fmt.Errorf("entity.yml $defs has %s, the name of a kind", k)
		}
		defs[k] = s
	}
	refs(entity, func(ref string) string {
		if !strings.HasPrefix(ref, "#/") {
			bad = append(bad, ref)
		}
		return ref
	})
	if len(bad) > 0 {
		return nil, fmt.Errorf("refs the bundle cannot resolve: %s", strings.Join(bad, ", "))
	}
	if only != "" {
		if err := narrow(entity, only); err != nil {
			return nil, err
		}
	}
	return json.MarshalIndent(entity, "", "  ")
}

// narrow makes the bundle entity the schema of one kind's entities: kind
// is that kind, only its if/then is kept and the other kinds' $defs go.
func narrow(entity map[string]any, kind string) error {
	entity["title"] = fmt.Sprintf("%v: %s", entity["title"], kind)
	props, _ := entity["properties"].(map[string]any)
	if props["kind"] == nil {
		return errors.New("entity.yml has no properties.kind")
	}
	props["kind"] = map[string]any{"description": "Must be `" + kind + "`: this schema is for " + kind + " entities only.", "const": kind}
	all, _ := entity["allOf"].([]any)
	var keep []any
	found := false
	for _, c := range all {
		cond, _ := c.(map[string]any)
		if p, _ := cond["if"].(map[string]any); p != nil {
			kp, _ := p["properties"].(map[string]any)
			if kc, _ := kp["kind"].(map[string]any); kc != nil {
				if kc["const"] != kind {
					continue
				}
				found = true
			}
		}
		keep = append(keep, c)
	}
	if !found {
		return fmt.Errorf("entity.yml has no if/then for %s", kind)
	}
	entity["allOf"] = keep
	defs, _ := entity["$defs"].(map[string]any)
	for _, other := range Kinds {
		if other != kind {
			delete(defs, other)
		}
	}
	return nil
}

// schemaMap reads one of the schemas as JSON values.
func schemaMap(name string) (map[string]any, error) {
	b, err := FS.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	m, ok := normalize(v).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a mapping", name)
	}
	return m, nil
}

// refs rewrites every $ref in v with f.
func refs(v any, f func(string) string) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && k == "$ref" {
				v[k] = f(s)
				continue
			}
			refs(x, f)
		}
	case []any:
		for _, x := range v {
			refs(x, f)
		}
	}
}

// Problem is one way a document does not fit: where in it, such as
// metadata.links[0].url ("" for the document itself), and what is wrong.
type Problem struct {
	Path    string
	Message string
}

func (p Problem) String() string {
	if p.Path == "" {
		return p.Message
	}
	return p.Path + ": " + p.Message
}

// Validate checks one document, as YAML or JSON decodes it, and answers
// what does not fit, nothing when it all does.
func (s *Schema) Validate(doc any) []Problem {
	b, err := json.Marshal(normalize(doc))
	if err != nil {
		return []Problem{{"", "cannot be read as JSON: " + err.Error()}}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return []Problem{{"", err.Error()}}
	}
	var ve *jsonschema.ValidationError
	if err := s.s.Validate(inst); !errors.As(err, &ve) {
		if err != nil {
			return []Problem{{"", err.Error()}}
		}
		return nil
	}
	var out []Problem
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			out = append(out, Problem{path(e.InstanceLocation), e.ErrorKind.LocalizedString(printer)})
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return out
}

var printer = message.NewPrinter(language.English)

// path writes a place in a document as people write it in YAML:
// metadata.links[0].url.
func path(tokens []string) string {
	var b strings.Builder
	for _, t := range tokens {
		if _, err := strconv.Atoi(t); err == nil {
			b.WriteByte('[')
			b.WriteString(t)
			b.WriteByte(']')
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(t)
	}
	return b.String()
}

// normalize turns what YAML decodes into what JSON encodes: maps with
// keys other than strings get string keys.
func normalize(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = normalize(x)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[fmt.Sprint(k)] = normalize(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = normalize(x)
		}
		return out
	}
	return v
}
