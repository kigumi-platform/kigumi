package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// coreKeys is every key core reads, as a dotted path.
func coreKeys() []string {
	out := append([]string{}, rootKeys...)
	for _, o := range configObjects[1:] {
		for _, k := range o.keys {
			out = append(out, o.path+"."+k)
		}
	}
	out = append(out, prefixed("plugins[]", pluginKeys)...)
	return out
}

func prefixed(path string, keys []string) []string {
	var out []string
	for _, k := range keys {
		out = append(out, path+"."+k)
	}
	return out
}

// TestReferenceExample keeps examples/kigumi.yml a reference: valid, and
// setting every key core reads, so a new option cannot be left out.
func TestReferenceExample(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "kigumi.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(data, filepath.Dir(path), env(map[string]string{"SCAFFOLDER_TOKEN": "x"})); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	var walk func(n *yaml.Node, path string)
	walk = func(n *yaml.Node, path string) {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				p := strings.TrimPrefix(path+"."+n.Content[i].Value, ".")
				set[p] = true
				if p != "plugins[].config" {
					walk(n.Content[i+1], p)
				}
			}
		case yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c, path+"[]")
			}
		}
	}
	walk(doc.Content[0], "")
	for _, k := range coreKeys() {
		if !set[k] {
			t.Errorf("%s does not set %s", path, k)
		}
	}
}

// configDocs are the pages that explain kigumi.yml: docs/configuration.md
// and those under docs/configuration/.
func configDocs(t *testing.T) map[string]string {
	t.Helper()
	docs := filepath.Join("..", "..", "docs")
	pages, err := filepath.Glob(filepath.Join(docs, "configuration", "*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("no pages in docs/configuration (%v)", err)
	}
	out := map[string]string{}
	for _, p := range append(pages, filepath.Join(docs, "configuration.md")) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = string(b)
	}
	return out
}

// TestReferenceDocs keeps the configuration docs complete and true: every
// key core reads is in an example and has a table row, and no example or
// row has a key core does not read.
func TestReferenceDocs(t *testing.T) {
	known := map[string]bool{}
	for _, k := range coreKeys() {
		known[k] = true
	}
	for object, keys := range pluginObjects {
		for _, k := range prefixed("plugins[]."+object, keys) {
			known[k] = true
		}
	}
	for _, k := range prefixed("pickers.<name>", pickerKeys) {
		known[k] = true
	}

	block := regexp.MustCompile("(?s)```yaml\n(.*?)```")
	row := regexp.MustCompile("(?m)^\\| `([a-zA-Z]+(?:[.\\[][^`]*)?)` \\|")
	// Keys below these are the plugins' and pickers' own, or names.
	free := map[string]bool{"plugins[].config": true, "plugins[].env": true, "plugins[].delegation": true, "pickers.<name>.params": true}
	set, rows := map[string]bool{}, map[string]bool{}
	for page, doc := range configDocs(t) {
		var walk func(n *yaml.Node, path string)
		walk = func(n *yaml.Node, path string) {
			switch n.Kind {
			case yaml.MappingNode:
				for i := 0; i+1 < len(n.Content); i += 2 {
					key := n.Content[i].Value
					if path == "pickers" {
						key = "<name>"
					}
					p := strings.TrimPrefix(path+"."+key, ".")
					set[p] = true
					if !known[p] && p != "pickers.<name>" {
						t.Errorf("%s: an example sets %s, which core does not read", page, p)
					}
					if !free[p] {
						walk(n.Content[i+1], p)
					}
				}
			case yaml.SequenceNode:
				for _, c := range n.Content {
					walk(c, path+"[]")
				}
			}
		}
		for _, m := range block.FindAllStringSubmatch(doc, -1) {
			var example yaml.Node
			if err := yaml.Unmarshal([]byte(m[1]), &example); err != nil {
				t.Errorf("%s: an example is not YAML: %v\n%s", page, err, m[1])
				continue
			}
			if len(example.Content) == 0 || mapValue(example.Content[0], "kind") != nil {
				continue // a comment alone, or a catalog entity
			}
			walk(example.Content[0], "")
		}
		for _, m := range row.FindAllStringSubmatch(doc, -1) {
			root, _, _ := strings.Cut(m[1], ".")
			if root = strings.TrimSuffix(root, "[]"); !slices.Contains(rootKeys, root) {
				continue // a table of something else, such as values
			}
			rows[m[1]] = true
			if !known[m[1]] {
				t.Errorf("%s: a table has %s, which core does not read", page, m[1])
			}
		}
	}
	for k := range known {
		if !set[k] {
			t.Errorf("no example in docs/configuration sets %s", k)
		}
		if k != "apiVersion" && !strings.Contains(k, ".") {
			continue // a section; the tables have its keys
		}
		if !rows[k] {
			t.Errorf("no table in docs/configuration has %s", k)
		}
	}
}
