package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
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

	schema, err := m.compileSchema()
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
	// The schema came from YAML too, so normalize its defaults the same way.
	var norm map[string]any
	if raw, err = json.Marshal(m.ConfigSchema); err == nil {
		err = json.Unmarshal(raw, &norm)
	}
	if err != nil {
		return nil, fmt.Errorf("configSchema is not JSON-compatible: %w", err)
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

func (m *Manifest) compileSchema() (*jsonschema.Schema, error) {
	raw, err := json.Marshal(m.ConfigSchema)
	if err != nil {
		return nil, fmt.Errorf("not JSON-compatible: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(schemaURL, doc); err != nil {
		return nil, err
	}
	return c.Compile(schemaURL)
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

// failures flattens a validation error into "<json pointer>: <message>" lines.
// A missing required property is reported at the property's own pointer.
func failures(ve *jsonschema.ValidationError) []string {
	var lines []string
	for _, u := range ve.BasicOutput().Errors {
		if u.Error == nil {
			continue
		}
		msg := u.Error.String()
		loc := u.InstanceLocation
		if names, ok := missingProperties(msg); ok {
			for _, n := range names {
				lines = append(lines, fmt.Sprintf("%s/%s: missing", loc, escapePointer(n)))
			}
			continue
		}
		if loc == "" {
			loc = "/"
		}
		lines = append(lines, fmt.Sprintf("%s: %s", loc, msg))
	}
	return lines
}

// missingProperties extracts the names from "missing property 'a'" or
// "missing properties 'a', 'b'".
func missingProperties(msg string) ([]string, bool) {
	if !strings.HasPrefix(msg, "missing propert") {
		return nil, false
	}
	var names []string
	for i, part := range strings.Split(msg, "'") {
		if i%2 == 1 { // quoted segments are the property names
			names = append(names, part)
		}
	}
	return names, len(names) > 0
}

func escapePointer(s string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(s)
}
