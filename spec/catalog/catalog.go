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

// FS holds entity.yml, kinds/<kind>.yml and selector.yml.
//
//go:embed entity.yml kinds/*.yml selector.yml
var FS embed.FS

// base is where the schemas' $ids live; entity.yml refers to the kinds
// relative to it.
const base = "https://kigumi.sadman.xyz/schemas/catalog/"

// EntityURL is the $id of entity.yml.
const EntityURL = base + "entity.yml"

// Schema checks entity documents.
type Schema struct{ s *jsonschema.Schema }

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
