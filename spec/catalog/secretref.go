package catalog

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Secrets are never written in the catalog. A kind names one by where it
// is kept with entity.yml's secretRef, {store, key, property}: a SecretStore
// and a key under its path, which tools read with their own access; and Decode
// refuses an entity with what looks like a secret anywhere in it.

// SecretRefField is a place in a kind's spec that names a secret by where
// it is kept (entity.yml's secretRef, marked x-kigumi-secret-ref).
type SecretRefField struct {
	Kind string // the kind ref, such as repository
	// Name is its path in the spec: credentials.read; items[].token for a
	// field of each item of a list; secrets{} for each value of a map.
	Name string
}

// SecretRefFields are the secret refs of every built-in kind, in Kinds
// order, then as each schema lists them.
var SecretRefFields []SecretRefField

// secretRefsIn reads the secret refs under obj, the schema of a mapping
// at prefix in the spec, as refFieldsIn reads ref fields.
func secretRefsIn(kref string, root, obj *yaml.Node, prefix string, seen []string) []SecretRefField {
	root, obj = sharedDef(root, obj)
	obj, seen, ok := localDef(root, obj, seen)
	if !ok {
		return nil
	}
	props := get(obj, "properties")
	if props == nil {
		return nil
	}
	var out []SecretRefField
	for i := 0; i+1 < len(props.Content); i += 2 {
		p, name := props.Content[i+1], prefix+props.Content[i].Value
		if isSecretRef(root, p) {
			out = append(out, SecretRefField{kref, name})
			continue
		}
		inner, each, in := inside(root, p)
		if each != "" && isSecretRef(in, inner) {
			out = append(out, SecretRefField{kref, name + each})
			continue
		}
		out = append(out, secretRefsIn(kref, in, inner, name+each+".", seen)...)
	}
	return out
}

// isSecretRef reports whether the property's schema, or the def it
// refers to, is marked x-kigumi-secret-ref.
func isSecretRef(root, p *yaml.Node) bool {
	// A def may itself refer to another, as an extra kind's own def to
	// entity.yml's; a few steps reach any real schema.
	for range 4 {
		if str(get(p, "x-kigumi-secret-ref")) == "true" {
			return true
		}
		r, def := sharedDef(root, p)
		if def == p {
			var ok bool
			if def, _, ok = localDef(root, p, nil); !ok || def == p {
				return false
			}
		}
		root, p = r, def
	}
	return false
}

// SecretRefs answers where the spec of the kind of documents with
// apiVersion and kind names secrets, as paths such as credentials.read.
func (s *KindSet) SecretRefs(apiVersion, kind string) []string {
	group, name, x, problem := s.kindOf(apiVersion, kind)
	switch {
	case problem != "":
		return nil
	case x != nil:
		return x.Secrets
	}
	var out []string
	for _, f := range SecretRefFields {
		if f.Kind == KindRef(group, name) {
			out = append(out, f.Name)
		}
	}
	return out
}

// checkSecretRefs checks that each secret ref of the entity names where a
// secret is kept, {store, key} and maybe property, never the secret.
func (s *KindSet) checkSecretRefs(e *Entity) []string {
	var probs []string
	for _, path := range s.SecretRefs(e.APIVersion, e.Kind) {
		for _, site := range sitesOf(e.Spec, path) {
			if msg := checkSecretRef(site.v); msg != "" {
				probs = append(probs, "spec."+site.at+": "+msg)
			}
		}
	}
	return probs
}

// checkSecretRef says what is wrong with a secret ref, "" when nothing. It
// never repeats the value, which may be the secret itself.
func checkSecretRef(v any) string {
	const want = "want {store, key} naming where the secret is kept, such as {store: payments-prod, key: github}, never the secret"
	m, ok := v.(map[string]any)
	if !ok {
		return want
	}
	for _, k := range []string{"store", "key"} {
		if s, _ := m[k].(string); strings.TrimSpace(s) == "" {
			return k + " is required; " + want
		}
	}
	if msg := CheckSecretPath(m["key"]); msg != "" {
		return "key: " + msg
	}
	if p, ok := m["property"]; ok {
		if s, _ := p.(string); strings.TrimSpace(s) == "" {
			return "property must be a name, such as token, when it is given"
		}
	}
	return ""
}

// CheckSecretPath says what is wrong with a SecretStore's path, a key or a
// folder under it, "" when nothing: teams/payments, never /teams,
// teams/../x or teams//payments. So a path always stays inside the one it
// is added to, whatever backend reads it. It never repeats the value.
func CheckSecretPath(v any) string {
	s, ok := v.(string)
	switch {
	case !ok || strings.TrimSpace(s) == "":
		return "want a path, such as teams/payments"
	case strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/"):
		return "no / at its start or end"
	case strings.Contains(s, `\`):
		return "folders are separated by /"
	case strings.ContainsFunc(s, unicode.IsControl):
		return "no control characters"
	}
	for _, seg := range strings.Split(s, "/") {
		switch strings.TrimSpace(seg) {
		case "":
			return "an empty folder name (//)"
		case ".", "..":
			return "no . or .. in it"
		case seg:
		default:
			// Backends trim it, and would then answer for another name.
			return "no space at the start or end of a name"
		}
	}
	return ""
}

// checkSecretPaths checks the folders of spec.secretPaths.
func checkSecretPaths(spec map[string]any) []string {
	var probs []string
	for _, site := range sitesOf(spec, "secretPaths[].path") {
		if msg := CheckSecretPath(site.v); msg != "" {
			probs = append(probs, "spec."+site.at+": "+msg)
		}
	}
	return probs
}

// checkSecretStore checks a SecretStore's path. Whether its owner can use
// the path is the connection's to say, not the file's.
func checkSecretStore(spec map[string]any) []string {
	v, ok := spec["path"]
	if !ok {
		return nil
	}
	if msg := CheckSecretPath(v); msg != "" {
		return []string{"spec.path: " + msg}
	}
	return nil
}

// secretPatterns are what a value that is a secret looks like, each with
// what it is called in a problem. Only shapes that are secrets whatever
// surrounds them, so a value that is not one is never refused.
var secretPatterns = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`), "a private key"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}`), "a GitHub token"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`), "a GitHub token"},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`), "a GitLab token"},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), "a Slack token"},
	{regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`), "an AWS access key"},
	// A password in a URL; not a placeholder a template fills in, such
	// as ${TOKEN} or {token}.
	{regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s/@:]+:[^\s/@${][^\s/@]*@`), "a password in a URL"},
}

// SecretKind says what kind of secret s looks like, such as "a GitHub
// token", or "" when it looks like none.
func SecretKind(s string) string {
	for _, p := range secretPatterns {
		if p.re.MatchString(s) {
			return p.what
		}
	}
	return ""
}

// secretsIn answers a problem for each value of the document that looks
// like a secret, naming where it is and what it looks like, never the
// value.
func secretsIn(doc *yaml.Node) []string {
	var probs []string
	var walk func(n *yaml.Node, at string)
	walk = func(n *yaml.Node, at string) {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				key := n.Content[i].Value
				if at != "" {
					key = at + "." + key
				}
				walk(n.Content[i+1], key)
			}
		case yaml.SequenceNode:
			for i, c := range n.Content {
				walk(c, at+"["+strconv.Itoa(i)+"]")
			}
		case yaml.ScalarNode:
			if what := SecretKind(n.Value); what != "" {
				probs = append(probs, fmt.Sprintf("%s holds what looks like %s: secrets never go in the catalog, so the entity is not loaded. Remove it, rotate it, and name where it is kept instead", at, what))
			}
		case yaml.AliasNode:
			// Its anchor is read where it is.
		}
	}
	walk(doc, "")
	return probs
}
