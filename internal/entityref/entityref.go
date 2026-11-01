// Package entityref parses and formats catalog entity references such as
// user:default/alice.
package entityref

import (
	"fmt"
	"regexp"
	"strings"
)

var segment = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// Ref identifies a catalog entity.
type Ref struct {
	Kind      string
	Namespace string
	Name      string
}

// String returns the full form, kind:namespace/name.
func (r Ref) String() string {
	return r.Kind + ":" + r.Namespace + "/" + r.Name
}

// Parse parses name, ns/name, kind:name or kind:ns/name. Missing parts become
// defaultKind and "default". Kind, namespace and name are lowercased and must
// each match [a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?.
func Parse(ref, defaultKind string) (Ref, error) {
	kind, rest := defaultKind, ref
	if k, r, ok := strings.Cut(ref, ":"); ok {
		kind, rest = k, r
	}
	ns, name := "default", rest
	if n, r, ok := strings.Cut(rest, "/"); ok {
		ns, name = n, r
	}
	out := Ref{
		Kind:      strings.ToLower(kind),
		Namespace: strings.ToLower(ns),
		Name:      strings.ToLower(name),
	}
	for _, part := range []struct{ what, v string }{{"kind", out.Kind}, {"namespace", out.Namespace}, {"name", out.Name}} {
		if !segment.MatchString(part.v) {
			return Ref{}, fmt.Errorf("invalid entity ref %q: bad %s %q", ref, part.what, part.v)
		}
	}
	return out, nil
}
