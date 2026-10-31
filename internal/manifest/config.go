package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const schemaURL = "kigumi:///config-schema.json"

// ResolveConfig returns a copy of cfg (nil means empty) with the defaults from
// ConfigSchema applied, validated against that schema. Without a schema the
// config passes through unchanged.
func (m *Manifest) ResolveConfig(cfg map[string]any) (map[string]any, error) {
	if m.ConfigSchema == nil {
		if cfg == nil {
			return map[string]any{}, nil
		}
		return deepCopy(cfg).(map[string]any), nil
	}

	norm, schema, err := m.schema()
	if err != nil {
		return nil, fmt.Errorf("configSchema: %w", err)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	// Round-trip through JSON so numbers and nested maps have JSON types and
	// the result shares nothing with the input.
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("config is not JSON-compatible: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("config is not a JSON object: %w", err)
	}
	applyDefaults(norm, out)

	raw, err = json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("config is not JSON-compatible: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := schema.Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return nil, errors.New(strings.Join(failures(ve), "\n"))
		}
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return out, nil
}

// schema normalizes ConfigSchema to JSON types (YAML decodes numbers as int)
// and compiles it. The normalized map is what defaults are read from.
func (m *Manifest) schema() (map[string]any, *jsonschema.Schema, error) {
	raw, err := json.Marshal(m.ConfigSchema)
	if err != nil {
		return nil, nil, fmt.Errorf("not JSON-compatible: %w", err)
	}
	var norm map[string]any
	if err := json.Unmarshal(raw, &norm); err != nil {
		return nil, nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(schemaURL, doc); err != nil {
		return nil, nil, err
	}
	compiled, err := c.Compile(schemaURL)
	if err != nil {
		return nil, nil, err
	}
	return norm, compiled, nil
}

// applyDefaults fills absent properties of obj from the "default" keywords in
// schema, recursing into object properties.
func applyDefaults(schema map[string]any, obj map[string]any) {
	props, _ := schema["properties"].(map[string]any)
	for name, p := range props {
		ps, ok := p.(map[string]any)
		if !ok {
			continue
		}
		v, present := obj[name]
		if !present {
			def, hasDef := ps["default"]
			if !hasDef {
				continue
			}
			v = deepCopy(def)
			obj[name] = v
		}
		if child, ok := v.(map[string]any); ok {
			applyDefaults(ps, child)
		}
	}
}

// deepCopy copies maps and slices; scalars are immutable and shared.
func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if t == nil {
			return t
		}
		c := make(map[string]any, len(t))
		for k, e := range t {
			c[k] = deepCopy(e)
		}
		return c
	case []any:
		c := make([]any, len(t))
		for i, e := range t {
			c[i] = deepCopy(e)
		}
		return c
	}
	return v
}

// failures flattens a validation error into sorted "<json pointer>: <message>"
// lines, one per leaf cause. A missing required property is reported at the
// property's own pointer.
func failures(ve *jsonschema.ValidationError) []string {
	p := message.NewPrinter(language.English)
	var lines []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		var loc strings.Builder
		for _, t := range e.InstanceLocation {
			loc.WriteString("/" + escapePointer(t))
		}
		if req, ok := e.ErrorKind.(*kind.Required); ok {
			for _, n := range req.Missing {
				lines = append(lines, fmt.Sprintf("%s/%s: missing", loc.String(), escapePointer(n)))
			}
			return
		}
		at := loc.String()
		if at == "" {
			at = "/"
		}
		lines = append(lines, fmt.Sprintf("%s: %s", at, e.ErrorKind.LocalizedString(p)))
	}
	walk(ve)
	sort.Strings(lines)
	return lines
}

func escapePointer(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}
