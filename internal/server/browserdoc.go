package server

import (
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// browserCapabilities maps each capability whose contract is marked
// x-kigumi-browser: true to that contract. Browsers call such a capability at
// /api/_cap/<capability>, and core serves a browser version of its contract
// (deriveBrowserDoc).
var browserCapabilities = sync.OnceValue(func() map[string][]byte {
	out := map[string][]byte{}
	for _, c := range capabilityDocs() {
		src, err := fs.ReadFile(apispec.FS, "capabilities/"+c+"/openapi.yml")
		if err != nil {
			continue
		}
		var doc struct {
			Browser bool `yaml:"x-kigumi-browser"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("spec %s: %v", c, err)) // embedded at build time; tests catch it
		}
		if doc.Browser {
			out[c] = src
		}
	}
	return out
})

// deriveBrowserDoc rewrites a capability contract for browsers, titled title:
// the same operations at /api/_cap/<capability>, authenticated by the user's
// session (which the browser sends by itself, so the document names no
// scheme) instead of a plugin token. An operation marked x-kigumi-anonymous
// says `security: []`: it needs no sign-in. Paths lose their
// /_kigumi/cap/<capability> prefix and get it back as the server.
func deriveBrowserDoc(capability, title string, src []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("not a mapping")
	}
	root := doc.Content[0]
	mapDel(root, "x-kigumi-browser")
	if info := mapGet(root, "info"); info != nil {
		mapSet(info, "title", scalar(title))
	}

	prefix := "/_kigumi/cap/" + capability
	paths := mapGet(root, "paths")
	anonymous := false
	if paths == nil || paths.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("no paths")
	}
	for i := 0; i+1 < len(paths.Content); i += 2 {
		k, item := paths.Content[i], paths.Content[i+1]
		rest, ok := strings.CutPrefix(k.Value, prefix)
		if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
			return nil, fmt.Errorf("path %s is not under %s", k.Value, prefix)
		}
		if rest == "" {
			rest = "/"
		}
		k.Value = rest
		for j := 1; j < len(item.Content); j += 2 {
			op := item.Content[j]
			if op.Kind != yaml.MappingNode {
				continue
			}
			mapDel(op, "security")
			if a := mapGet(op, "x-kigumi-anonymous"); a != nil && a.Value == "true" {
				mapSet(op, "security", &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle})
				anonymous = true
			}
		}
	}

	var servers yaml.Node
	if err := yaml.Unmarshal([]byte(fmt.Sprintf("- url: /api/_cap/%s\n", capability)), &servers); err != nil {
		return nil, err
	}
	mapSet(root, "servers", servers.Content[0])
	mapDel(root, "security")
	if comps := mapGet(root, "components"); comps != nil {
		mapDel(comps, "securitySchemes")
	}
	if info := mapGet(root, "info"); info != nil {
		desc := "Called from the browser with the signed-in user's session; the answers are what that user may see."
		if anonymous {
			desc += " Operations with no security need nobody signed in: core forwards them without anyone's identity, whoever calls."
		}
		if d := mapGet(info, "description"); d != nil && d.Value != "" {
			desc += "\n\n" + d.Value
		}
		mapSet(info, "description", &yaml.Node{Kind: yaml.ScalarNode, Value: desc})
	}

	return yaml.Marshal(&doc)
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

// browserOp is one operation a browser contract lists: its method and its
// path's segments below /_kigumi/cap/<capability>, "{...}" matching any one
// segment.
type browserOp struct {
	method string
	segs   []string
	read   bool // x-kigumi-read: changes nothing, whatever its method
	// anonymous is x-kigumi-anonymous: core forwards it without
	// authenticating the caller, as nobody's.
	anonymous bool
	// webhook is x-kigumi-webhook: an anonymous operation limited by the
	// webhook rate limit, not the anonymous one.
	webhook bool
}

var browserMethods = []string{"get", "put", "post", "delete", "patch"}

// browserOps maps each browser capability to the operations its contract
// lists: all a browser may call there.
var browserOps = sync.OnceValue(func() map[string][]browserOp {
	out := map[string][]browserOp{}
	for c, src := range browserCapabilities() {
		var doc struct {
			Paths map[string]map[string]any `yaml:"paths"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("spec %s: %v", c, err)) // embedded at build time; tests catch it
		}
		prefix := pluginCapPrefix + "/" + c
		for p, item := range doc.Paths {
			rest, ok := strings.CutPrefix(p, prefix)
			if !ok {
				panic(fmt.Sprintf("spec %s: path %s is not under %s", c, p, prefix))
			}
			for _, m := range browserMethods {
				if op, ok := item[m].(map[string]any); ok {
					read, _ := op["x-kigumi-read"].(bool)
					anonymous, _ := op["x-kigumi-anonymous"].(bool)
					webhook, _ := op["x-kigumi-webhook"].(bool)
					if webhook && !anonymous {
						panic(fmt.Sprintf("spec %s: %s %s is x-kigumi-webhook but not x-kigumi-anonymous", c, m, p))
					}
					out[c] = append(out[c], browserOp{method: strings.ToUpper(m), segs: strings.Split(rest, "/"), read: read, anonymous: anonymous, webhook: webhook})
				}
			}
		}
	}
	return out
})

// browserAllows reports whether a browser may call method on path (below
// /_kigumi/cap/<capability>) of capability, whether the operation only reads
// (GET and HEAD, or x-kigumi-read) and whether it is anonymous
// (x-kigumi-anonymous), and else the methods the path takes (none for a path
// the contract does not list). HEAD goes with GET.
func browserAllows(capability, method, path string) (ok, read, anonymous bool, methods []string) {
	segs := strings.Split(path, "/")
	for _, op := range browserOps()[capability] {
		if !matchSegs(op.segs, segs) {
			continue
		}
		if op.method == method || op.method == http.MethodGet && method == http.MethodHead {
			return true, op.read || op.method == http.MethodGet, op.anonymous, nil
		}
		methods = append(methods, op.method)
	}
	slices.Sort(methods)
	return false, false, false, methods
}

// browserWebhook reports whether method on path of capability is an
// x-kigumi-webhook operation.
func browserWebhook(capability, method, path string) bool {
	segs := strings.Split(path, "/")
	for _, op := range browserOps()[capability] {
		if op.method == method && matchSegs(op.segs, segs) {
			return op.webhook
		}
	}
	return false
}

func matchSegs(tmpl, segs []string) bool {
	if len(tmpl) != len(segs) {
		return false
	}
	for i, t := range tmpl {
		if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
			if segs[i] == "" {
				return false
			}
		} else if t != segs[i] {
			return false
		}
	}
	return true
}
