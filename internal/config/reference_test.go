package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// coreKeys is every key core reads, as a dotted path.
func coreKeys() []string {
	out := append([]string{}, rootKeys...)
	for _, s := range []struct {
		path string
		keys []string
	}{{"server", serverKeys}, {"server.rateLimit", rateKeys}, {"server.rateLimit.user", limitKeys}, {"server.rateLimit.anonymous", limitKeys}, {"server.events", eventKeys}, {"server.events.publishRate", limitKeys}, {"server.metrics", metricKeys}, {"telemetry", telemKeys}, {"telemetry.tracing", traceKeys}, {"auth", authKeys}, {"auth.sessions", sessKeys}, {"auth.credentials", credKeys}, {"permissions", permKeys}, {"log", logKeys}, {"log.file", logFile}, {"log.access", accessKeys}, {"plugins[]", pluginKeys}} {
		for _, k := range s.keys {
			out = append(out, s.path+"."+k)
		}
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

// TestReferenceDocs keeps docs/configuration.md complete: every key core
// reads is in its example block and its table.
func TestReferenceDocs(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "configuration.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	block := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindStringSubmatch(doc)
	if block == nil {
		t.Fatalf("%s has no yaml block", path)
	}
	for _, k := range coreKeys() {
		key := k[strings.LastIndex(k, ".")+1:]
		if !regexp.MustCompile(`(?m)^[\s#-]*` + regexp.QuoteMeta(key) + `:`).MatchString(block[1]) {
			t.Errorf("%s: the yaml block has no %s", path, k)
		}
		if k != "apiVersion" && !strings.Contains(k, ".") {
			continue // a section; the table has its keys
		}
		// The table names plugins[].url with run: "`plugins[].run` / `url`".
		if !strings.Contains(doc, "| `"+k+"`") && !(k == "plugins[].url" && strings.Contains(doc, "| `plugins[].run` / `url`")) {
			t.Errorf("%s: the table has no row for %s", path, k)
		}
	}
}
