package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Redacted stands in for a value Show leaves out.
const Redacted = "<redacted>"

// secretKey matches the keys whose values Show leaves out, wherever they
// are, plugins' config too: they are named like secrets.
var secretKey = regexp.MustCompile(`(?i)(password|passwd|secret|token|credential|apikey|privatekey|key|headers?|cookie)$`)

// Show answers the config as kigumi runs with it, defaults filled in, as
// YAML. Values of keys named like secrets, of plugins' env, and those a
// _FILE variable read are redacted. With origins, each value is commented
// with where it came from: a line of the file, a KIGUMI__ variable, the
// ${NAME}s it used, or the default.
func (c *Config) Show(origins bool) ([]byte, error) {
	var root yaml.Node
	if err := root.Encode(c); err != nil {
		return nil, err
	}
	prune(&root)
	c.annotate(&root, "", false, origins)
	return yaml.Marshal(&root)
}

// prune drops the keys of n with nothing set: an empty text, null, or an
// empty list or object once pruned. false and 0 stay, being values.
func prune(n *yaml.Node) {
	empty := func(v *yaml.Node) bool {
		switch v.Kind {
		case yaml.ScalarNode:
			return v.Tag == "!!null" || v.Tag == "!!str" && v.Value == ""
		case yaml.MappingNode, yaml.SequenceNode:
			return len(v.Content) == 0
		}
		return false
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			prune(c)
		}
	case yaml.MappingNode:
		kept := n.Content[:0]
		for i := 0; i+1 < len(n.Content); i += 2 {
			prune(n.Content[i+1])
			if !empty(n.Content[i+1]) {
				kept = append(kept, n.Content[i], n.Content[i+1])
			}
		}
		n.Content = kept
	}
}

func (c *Config) annotate(n *yaml.Node, path string, secret, origins bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			p := join(path, key)
			inner := secret || secretKey.MatchString(key) || strings.HasSuffix(path, "].env") && strings.HasPrefix(path, "plugins[")
			c.annotate(n.Content[i+1], p, inner, origins)
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			c.annotate(item, path+"["+strconv.Itoa(i)+"]", secret, origins)
		}
	case yaml.ScalarNode:
		env, fromEnv := c.envOf(path)
		if (secret || fromEnv && env.file != "") && n.Value != "" && n.Tag != "!!null" {
			n.Value, n.Tag, n.Style = Redacted, "!!str", 0
		}
		if origins {
			n.LineComment = c.origin(path, env, fromEnv)
		}
	}
}

// envOf answers the KIGUMI__ variable that set path, or an object or list
// path is in.
func (c *Config) envOf(path string) (envSetting, bool) {
	best, found := "", false
	for p, s := range c.env {
		if s.added {
			continue
		}
		if (path == p || strings.HasPrefix(path, p+".") || strings.HasPrefix(path, p+"[")) && (!found || len(p) > len(best)) {
			best, found = p, true
		}
	}
	return c.env[best], found
}

func (c *Config) origin(path string, env envSetting, fromEnv bool) string {
	switch {
	case fromEnv && env.file != "":
		return fmt.Sprintf("%s (%s)", env.name, env.file)
	case fromEnv:
		return env.name
	}
	var where string
	if l := c.lines[path]; l > 0 {
		where = "line " + strconv.Itoa(l)
	}
	if refs := c.refs[path]; len(refs) > 0 {
		names := make([]string, len(refs))
		for i, r := range refs {
			names[i] = "${" + r + "}"
		}
		where = strings.TrimSpace(where + " " + strings.Join(names, " "))
	}
	if where == "" {
		return "default"
	}
	return where
}
