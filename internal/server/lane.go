package server

import (
	"errors"
	"fmt"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

// Each auth plugin hands core the names of its users and groups in its own
// lane. Users live in the default namespace. A plugin given a prefix in
// kigumi.yml (identity.prefix) has every name it hands over prefixed,
// <prefix>.<name>, so a user or group of one sign-in population can never
// be claimed by another: corp carol and Google's carol are two users. A
// plugin without one (the primary directory) may not hand over a name
// starting with any configured prefix and a dot. Names are refused, never
// rewritten another way: a bad name is a broken or hostile plugin.

// IdentityPrefixes maps an auth plugin's name to its identity prefix; plugins
// without one are absent.
type IdentityPrefixes map[string]string

// identityLane is how core maps one auth plugin's names.
type identityLane struct {
	prefix string   // "" for none
	others []string // every configured prefix, for a plugin without one
}

// lane answers the lane of the auth plugin named name.
func (p IdentityPrefixes) lane(name string) identityLane {
	if prefix := p[name]; prefix != "" {
		return identityLane{prefix: prefix}
	}
	l := identityLane{}
	for _, prefix := range p {
		l.others = append(l.others, prefix)
	}
	return l
}

// toCore maps a ref a plugin hands over, of kind user or group, to core's.
// delegated refs, the users a credential such as an API token acts for, are
// core's already: they must only be in the default namespace.
func (l identityLane) toCore(r entityref.Ref, delegated bool) (entityref.Ref, error) {
	if r.Namespace != "default" {
		return r, fmt.Errorf("%s %q is not in the default namespace", r.Kind, r.String())
	}
	switch {
	case delegated:
	case l.prefix != "":
		r.Name = l.prefix + "." + r.Name
		if _, err := entityref.Parse(r.String(), r.Kind); err != nil {
			return r, fmt.Errorf("%s %q is too long with the prefix %q", r.Kind, r.Name, l.prefix)
		}
	default:
		for _, prefix := range l.others {
			if strings.HasPrefix(r.Name, prefix+".") {
				return r, fmt.Errorf("%s %q starts with the identity prefix %q of another auth plugin", r.Kind, r.String(), prefix)
			}
		}
	}
	return r, nil
}

// toPlugin maps core's user ref back to the name the plugin knows them by,
// as for a session check or a user lookup.
func (l identityLane) toPlugin(sub string) (string, error) {
	r, err := entityref.Parse(sub, "user")
	if err != nil {
		return "", err
	}
	if l.prefix != "" {
		name, ok := strings.CutPrefix(r.Name, l.prefix+".")
		if !ok {
			return "", errors.New("user " + sub + " is not of this auth plugin")
		}
		r.Name = name
	}
	return r.String(), nil
}
