package server

import (
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// browserDoc is the browser version of a capability contract: the same
// operations at /api/_cap/<capability>, authenticated by the user's session
// instead of a plugin token.
type browserDoc struct {
	title string
	body  []byte
}

var browserDocs = sync.OnceValue(func() map[string]browserDoc {
	out := map[string]browserDoc{}
	for _, c := range capabilityDocs() {
		src, err := fs.ReadFile(apispec.FS, "capabilities/"+c+"/openapi.yml")
		if err != nil {
			continue
		}
		if d, ok, err := deriveBrowserDoc(c, src); err != nil {
			panic(fmt.Sprintf("spec %s: %v", c, err)) // embedded at build time; tests catch it
		} else if ok {
			out[c] = d
		}
	}
	return out
})

// deriveBrowserDoc rewrites a contract marked with x-kigumi-browser: paths
// lose their /_kigumi/cap/<capability> prefix and get it back as the server
// /api/_cap/<capability>, operations lose their plugin-token security and the
// document uses the session instead.
func deriveBrowserDoc(capability string, src []byte) (browserDoc, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return browserDoc{}, false, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return browserDoc{}, false, fmt.Errorf("not a mapping")
	}
	root := doc.Content[0]
	mark := mapGet(root, "x-kigumi-browser")
	if mark == nil {
		return browserDoc{}, false, nil
	}
	title := capability
	if t := mapGet(mark, "title"); t != nil && t.Value != "" {
		title = t.Value
	}
	mapDel(root, "x-kigumi-browser")
	if info := mapGet(root, "info"); info != nil {
		mapSet(info, "title", scalar(title))
	}

	prefix := "/_kigumi/cap/" + capability
	paths := mapGet(root, "paths")
	if paths == nil || paths.Kind != yaml.MappingNode {
		return browserDoc{}, false, fmt.Errorf("no paths")
	}
	for i := 0; i+1 < len(paths.Content); i += 2 {
		k, item := paths.Content[i], paths.Content[i+1]
		rest, ok := strings.CutPrefix(k.Value, prefix)
		if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
			return browserDoc{}, false, fmt.Errorf("path %s is not under %s", k.Value, prefix)
		}
		if rest == "" {
			rest = "/"
		}
		k.Value = rest
		for j := 1; j < len(item.Content); j += 2 {
			if item.Content[j].Kind == yaml.MappingNode {
				mapDel(item.Content[j], "security")
			}
		}
	}

	var servers, schemes, security yaml.Node
	if err := yaml.Unmarshal([]byte(fmt.Sprintf("- url: /api/_cap/%s\n", capability)), &servers); err != nil {
		return browserDoc{}, false, err
	}
	if err := yaml.Unmarshal([]byte("session:\n  type: apiKey\n  in: cookie\n  name: session\n  description: The session cookie of whichever auth plugin logged the user in. Its name depends on the plugin.\n"), &schemes); err != nil {
		return browserDoc{}, false, err
	}
	if err := yaml.Unmarshal([]byte("- session: []\n"), &security); err != nil {
		return browserDoc{}, false, err
	}
	mapSet(root, "servers", servers.Content[0])
	mapSet(root, "security", security.Content[0])
	comps := mapGet(root, "components")
	if comps == nil {
		comps = &yaml.Node{Kind: yaml.MappingNode}
		mapSet(root, "components", comps)
	}
	mapSet(comps, "securitySchemes", schemes.Content[0])

	body, err := yaml.Marshal(&doc)
	if err != nil {
		return browserDoc{}, false, err
	}
	return browserDoc{title, body}, true, nil
}

func scalar(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: v} }

func mapGet(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func mapSet(m *yaml.Node, key string, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = v
			return
		}
	}
	m.Content = append(m.Content, scalar(key), v)
}

func mapDel(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}
