package catalog

import (
	"bytes"
	"encoding/json"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SelectorURL is the $id of selector.yml.
const SelectorURL = base + "selector.yml"

// CompileSelector compiles selector.yml, the schema of an entity selector:
// the one description of a set of entities that every plugin and page that
// picks entities takes. Validate checks a selector as YAML or JSON decodes
// it.
func CompileSelector() (*Schema, error) {
	m, err := schemaMap("selector.yml")
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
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
	if err := c.AddResource(SelectorURL, doc); err != nil {
		return nil, err
	}
	sch, err := c.Compile(SelectorURL)
	if err != nil {
		return nil, err
	}
	return &Schema{sch}, nil
}
