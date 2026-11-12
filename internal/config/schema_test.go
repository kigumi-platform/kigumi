package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

func compileSchema(t *testing.T, schema map[string]any) *jsonschema.Schema {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(SchemaID, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(SchemaID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// yamlInstance decodes YAML into what the schema validator takes.
func yamlInstance(t *testing.T, src string) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(src), &v); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

// TestSchemaCoversConfig keeps the schema in step with what core reads:
// every key, and nothing else, each described.
func TestSchemaCoversConfig(t *testing.T) {
	inSchema := map[string]bool{}
	var walk func(s map[string]any, path string)
	walk = func(s map[string]any, path string) {
		props, _ := s["properties"].(map[string]any)
		for k, v := range props {
			sub := v.(map[string]any)
			p := strings.TrimPrefix(path+"."+k, ".")
			inSchema[p] = true
			if d, _ := sub["description"].(string); d == "" && !strings.HasPrefix(p, "pickers") {
				t.Errorf("%s has no description", p)
			}
			walk(sub, p)
			if items, ok := sub["items"].(map[string]any); ok {
				walk(items, p+"[]")
			}
		}
	}
	walk(Schema(), "")
	keys := coreKeys()
	for _, k := range navKeys {
		keys = append(keys, "plugins[].nav."+k)
	}
	for _, k := range pluginLog {
		keys = append(keys, "plugins[].log."+k)
	}
	for _, k := range identKeys {
		keys = append(keys, "plugins[].identity."+k)
	}
	for _, k := range keys {
		if !inSchema[k] {
			t.Errorf("the schema has no %s", k)
		}
		delete(inSchema, k)
	}
	for k := range inSchema {
		if !strings.HasPrefix(k, "pickers") { // keyed by name; checked below
			t.Errorf("the schema has %s, which core does not read", k)
		}
	}
	picker := Schema()["properties"].(map[string]any)["pickers"].(map[string]any)["additionalProperties"].(map[string]any)
	for _, k := range pickerKeys {
		if d, _ := picker["properties"].(map[string]any)[k].(map[string]any)["description"].(string); d == "" {
			t.Errorf("pickers.<name>.%s has no description", k)
		}
	}
}

func TestSchemaAcceptsTheExample(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "kigumi.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := compileSchema(t, Schema()).Validate(yamlInstance(t, string(data))); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaRejects(t *testing.T) {
	s := compileSchema(t, WithPluginConfigs(Schema(), map[string]map[string]any{
		"a": {"type": "object", "additionalProperties": false, "properties": map[string]any{"n": map[string]any{"type": "integer"}}},
	}))
	head := "apiVersion: kigumi/v1\nplugins:\n"
	for src, ok := range map[string]bool{
		head + "  - {name: a, run: ./a, config: {n: 1}}\n":                                                     true,
		head + "  - {name: b, run: ./b, config: {anything: x}}\n":                                              true, // no configSchema known
		head + "  - {name: a, run: ./a, config: {n: x}}\n":                                                     false,
		head + "  - {name: a, run: ./a, config: {m: 1}}\n":                                                     false,
		head + "  - {name: a, run: ./a, colour: red}\n":                                                        false,
		head + "  - {name: a}\n":                                                                               false,
		head + "  - {name: a, run: ./a, url: http://a:1, token: t}\n":                                          false,
		head + "  - {name: a, run: ./a}\nserver: {contractCheck: maybe}\n":                                     false,
		head + "  - {name: a, run: ./a}\npickers: {user: {source: a/entity, params: {kind: [User, Group]}}}\n": true,
		head + "  - {name: a, run: ./a}\npickers: {user: {source: a/entity, params: {q: x}}}\n":                false,
		head + "  - {name: a, run: ./a}\npickers: {user: {source: a/entity, params: {kind: ['a,b']}}}\n":       false,
		"plugins:\n  - {name: a, run: ./a}\n":                                                                  false,
	} {
		if err := s.Validate(yamlInstance(t, src)); (err == nil) != ok {
			t.Errorf("%s: %v, want ok %v", src, err, ok)
		}
	}
}
