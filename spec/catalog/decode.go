package catalog

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

// Decode reads entities as a catalog does: each document is decoded,
// checked and its refs expanded by the same rules wherever it is read, by
// the catalog plugin as by kigumi catalog validate, so both say the same of
// a file. The schemas say what is right; Decode says what a catalog loads,
// which is more lenient (a name in capitals loads, lowercased, with a
// problem).

// Entity is one entity as a catalog loads it from a document.
type Entity struct {
	APIVersion string
	Group      string // the kind's group: CoreGroup for a built-in kind
	Kind       string // as the kind names itself, such as Component or Policy
	Metadata   Metadata
	Spec       map[string]any // with the refs of RefFields in full
	Refs       []Ref          // the refs its spec makes, in field order
}

// Metadata is an entity's metadata; maps and lists are never nil.
type Metadata struct {
	Name, Namespace, Title, Description string
	Labels, Annotations                 map[string]string
	Tags                                []string
	Access                              any // kept as written
	Links                               []Link
}

// Link is one of metadata.links.
type Link struct {
	URL, Title, Icon, Type string
}

// Ref is a ref an entity's spec makes, as a relation each way.
type Ref struct {
	Field    string // where in the spec, such as owner or routes[1].activeDuring
	Relation string // from the entity to Target, such as ownedBy
	Inverse  string // from Target back, such as ownerOf
	Target   string // full ref
}

// Ref answers the entity's full ref, as RefOf.
func (e *Entity) Ref() string { return RefOf(e.Group, e.Kind, e.Metadata.Namespace, e.Metadata.Name) }

// Containment are the relations by which an entity is inside another, from
// it to what holds it: partOf (an API's, component's and resource's
// system, a system's domain, and the parent a subdomain, subsystem and
// subcomponent names), childOf (a group's parent) and instanceOf (what an
// Instance is one deployment of, so it is in that one's system). A
// selector's within, and whatever reads the hierarchy, follow them up.
var Containment = []string{"childOf", "instanceOf", "partOf"}

// RefField is a spec field that holds refs, as a kind's schema says.
type RefField struct {
	Kind string // the kind ref of the kind whose spec has it, such as component
	// Name is its path in the spec: owner; a.b for a field of a mapping;
	// routes[].activeDuring for a field of each item of a list of mappings;
	// secrets{}.store for a field of each value of a map.
	Name        string
	List        bool     // a list of refs, else one ref
	DefaultKind string   // the kind ref of a ref that names none
	Allowed     []string // the kind refs its refs may name; nil for any
	Literals    []string // values it may hold that are not refs, such as "*", kept as written
	Relation    string
	Inverse     string
}

// Kinds are the built-in kinds, as entity.yml names them.
var Kinds []string

// Tiers are the tiers an Environment may have, as kinds/environment.yml
// names them, from production down to other.
var Tiers []string

// RefFields are the ref fields of every built-in kind, from the kinds'
// schemas (x-kigumi-default-kind, x-kigumi-allowed-kinds, x-kigumi-relation and
// x-kigumi-inverse-relation), in Kinds order, then as each schema lists them.
var RefFields []RefField

func init() {
	entity, err := load("entity.yml")
	if err != nil {
		panic(err)
	}
	entityDoc = entity
	if alts := get(get(get(entity, "properties"), "kind"), "anyOf"); alts != nil {
		for _, alt := range alts.Content {
			if e := get(alt, "enum"); e != nil {
				_ = e.Decode(&Kinds)
			}
		}
	}
	if len(Kinds) == 0 {
		panic("entity.yml names no kinds")
	}
	for _, k := range Kinds {
		file, err := load("kinds/" + strings.ToLower(k) + ".yml")
		if err != nil {
			panic(err)
		}
		fields, err := refFieldsOf(strings.ToLower(k), file)
		if err != nil {
			panic(fmt.Sprintf("kinds/%s.yml: %v", strings.ToLower(k), err))
		}
		RefFields = append(RefFields, fields...)
		SecretRefFields = append(SecretRefFields, secretRefsIn(strings.ToLower(k), file, file, "", nil)...)
		builtinSelectors[strings.ToLower(k)] = selectorPathsOf(file, func(ref string) bool { return ref == "../selector.yml" })
	}
	for _, f := range RefFields {
		if err := f.check(); err != nil {
			panic(err)
		}
	}
	env, err := load("kinds/environment.yml")
	if err != nil {
		panic(err)
	}
	if e := get(get(get(env, "properties"), "tier"), "enum"); e != nil {
		_ = e.Decode(&Tiers)
	}
	if len(Tiers) == 0 {
		panic("kinds/environment.yml names no tiers")
	}
}

// check checks that the field's default kind is one it allows, once its
// kinds are kind refs.
func (f RefField) check() error {
	if f.Allowed != nil && !slices.Contains(f.Allowed, f.DefaultKind) {
		return fmt.Errorf("spec.%s: x-kigumi-default-kind %s is not in x-kigumi-allowed-kinds", f.Name, f.DefaultKind)
	}
	return nil
}

// refFieldsOf reads the ref fields of a kind, kref, from its schema: the
// properties with x-kigumi-default-kind, a list when they are an array or refs,
// at any depth: in mappings and in the items of lists of mappings, the
// schema's own $defs followed.
func refFieldsOf(kref string, schema *yaml.Node) ([]RefField, error) {
	return refFieldsIn(kref, schema, schema, "", nil)
}

// refFieldsIn reads the ref fields under obj, the schema of a mapping at
// prefix in the spec; seen are the $defs being read, so a schema that
// refers to itself, as a match with not does, ends.
func refFieldsIn(kref string, root, obj *yaml.Node, prefix string, seen []string) ([]RefField, error) {
	root, obj = sharedDef(root, obj)
	obj, seen, ok := localDef(root, obj, seen)
	if !ok {
		return nil, nil
	}
	var out []RefField
	props := get(obj, "properties")
	if props == nil {
		return nil, nil
	}
	for i := 0; i+1 < len(props.Content); i += 2 {
		p := props.Content[i+1]
		name := prefix + props.Content[i].Value
		def := str(get(p, "x-kigumi-default-kind"))
		if def == "" {
			// A mapping, or a list or map of mappings, may hold ref fields.
			inner, each, in := inside(root, p)
			fields, err := refFieldsIn(kref, in, inner, name+each+".", seen)
			if err != nil {
				return nil, err
			}
			out = append(out, fields...)
			continue
		}
		f := RefField{
			Kind: kref, Name: name,
			List:        strings.HasSuffix(str(get(p, "$ref")), "/refs") || str(get(p, "type")) == "array",
			DefaultKind: def, Relation: str(get(p, "x-kigumi-relation")), Inverse: str(get(p, "x-kigumi-inverse-relation")),
		}
		if a := get(p, "x-kigumi-allowed-kinds"); a != nil {
			if err := a.Decode(&f.Allowed); err != nil {
				return nil, fmt.Errorf("%s: x-kigumi-allowed-kinds: %v", f.Name, err)
			}
		}
		if l := get(p, "x-kigumi-ref-literals"); l != nil {
			if err := l.Decode(&f.Literals); err != nil {
				return nil, fmt.Errorf("%s: x-kigumi-ref-literals: %v", f.Name, err)
			}
			for _, s := range f.Literals {
				// A literal that reads as a ref would be one or the other by accident.
				if _, err := ParseRef(s, "group"); err == nil || s == "" || strings.Contains(s, ":") {
					return nil, fmt.Errorf("%s: x-kigumi-ref-literals: %q reads as a ref; a literal must not, such as \"*\"", f.Name, s)
				}
			}
		}
		if f.Relation == "" || f.Inverse == "" {
			return nil, fmt.Errorf("%s: a ref field needs x-kigumi-relation and x-kigumi-inverse-relation as well as x-kigumi-default-kind", f.Name)
		}
		out = append(out, f)
	}
	return out, nil
}

// inside answers the schema of the mappings a property holds, in root's
// document: its own for a mapping (each is ""), its items' for a list
// ("[]"), and its values' for a map of any names ("{}").
func inside(root, p *yaml.Node) (inner *yaml.Node, each string, in *yaml.Node) {
	r, def := sharedDef(root, p)
	if items := get(def, "items"); items != nil {
		return items, "[]", r
	}
	if vals := get(def, "additionalProperties"); vals != nil && vals.Kind == yaml.MappingNode && get(def, "properties") == nil {
		return vals, "{}", r
	}
	return p, "", root
}

var (
	nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
)

// entityDoc is entity.yml, whose $defs the kinds' schemas share.
var entityDoc *yaml.Node

// sharedDef follows obj's $ref when it is to one of entity.yml's $defs
// that is not a ref, such as repositories, by its path from a built-in
// kind (../entity.yml#/$defs/<name>) or its URL from an extra kind: it
// answers entity.yml and the def, for what the def holds to be read as
// the kind's own. Anything else is answered as given.
func sharedDef(root, obj *yaml.Node) (*yaml.Node, *yaml.Node) {
	ref := str(get(obj, "$ref"))
	name, ok := strings.CutPrefix(ref, "../entity.yml#/$defs/")
	if !ok {
		name, ok = strings.CutPrefix(ref, EntityURL+"#/$defs/")
	}
	if !ok || entityDoc == nil {
		return root, obj
	}
	if def := get(get(entityDoc, "$defs"), name); def != nil {
		return entityDoc, def
	}
	return root, obj
}

// localDef follows obj's $ref when it is to the schema's own $defs
// (#/$defs/<name>), once on any path: ok is false for one being read
// already. A $ref elsewhere, such as to entity.yml, is not followed.
func localDef(root, obj *yaml.Node, seen []string) (*yaml.Node, []string, bool) {
	name, ok := strings.CutPrefix(str(get(obj, "$ref")), "#/$defs/")
	if !ok {
		return obj, seen, true
	}
	if slices.Contains(seen, name) {
		return nil, seen, false
	}
	def := get(get(root, "$defs"), name)
	if def == nil {
		return nil, seen, false
	}
	return def, append(slices.Clip(seen), name), true
}

// refSite is one place in a spec that a ref field's path reaches: where,
// as people write it (routes[1].activeDuring), what it holds, and how to
// change it (nil removes it).
type refSite struct {
	at  string
	v   any
	set func(any)
}

// sitesOf answers the places in spec that path reaches, in order. Where
// the spec does not have the shape the path says, such as a list where a
// mapping should be, there is none: the schema says what is wrong.
func sitesOf(spec map[string]any, path string) []refSite {
	var out []refSite
	var walk func(m map[string]any, segs []string, at string)
	// each goes on into one item of a list or map, or answers it.
	each := func(item any, segs []string, at string, set func(any)) {
		if len(segs) == 1 {
			out = append(out, refSite{at, item, set})
		} else if mm, ok := item.(map[string]any); ok {
			walk(mm, segs[1:], at)
		}
	}
	walk = func(m map[string]any, segs []string, at string) {
		name, list := strings.CutSuffix(segs[0], "[]")
		name, values := strings.CutSuffix(name, "{}")
		v, ok := m[name]
		if !ok || v == nil {
			return
		}
		if at != "" {
			at += "."
		}
		at += name
		set := func(m map[string]any, name string) func(any) {
			return func(x any) {
				if x == nil {
					delete(m, name)
				} else {
					m[name] = x
				}
			}
		}
		switch {
		case list:
			l, _ := v.([]any)
			for i, item := range l {
				each(item, segs, fmt.Sprintf("%s[%d]", at, i), func(x any) { l[i] = x })
			}
		case values:
			mm, _ := v.(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(mm)) {
				each(mm[k], segs, at+"."+k, set(mm, k))
			}
		default:
			each(v, segs, at, set(m, name))
		}
	}
	walk(spec, strings.Split(path, "."), "")
	return out
}

// RedactRefs answers a copy of spec without the refs hidden reports in
// fields, the ref fields of its kind, at any depth, or nil when there are
// none: a single ref is removed, a list keeps the rest. Ref fields hold
// full refs once loaded; anything else in them is left alone.
func RedactRefs(spec map[string]any, fields []RefField, hidden func(ref string) bool) map[string]any {
	changes := false
	for _, f := range fields {
		for _, site := range sitesOf(spec, f.Name) {
			if redactValue(site.v, hidden) != nil {
				changes = true
			}
		}
	}
	if !changes {
		return nil
	}
	out := deepCopy(spec).(map[string]any)
	for _, f := range fields {
		for _, site := range sitesOf(out, f.Name) {
			if v := redactValue(site.v, hidden); v != nil {
				site.set(*v)
			}
		}
	}
	return out
}

// redactValue answers what a ref field's value becomes without the refs
// hidden reports, nil when it does not change; *nil removes it.
func redactValue(v any, hidden func(string) bool) *any {
	switch v := v.(type) {
	case string:
		if hidden(v) {
			var none any
			return &none
		}
	case []any:
		keep := []any{}
		for _, item := range v {
			if s, ok := item.(string); ok && hidden(s) {
				continue
			}
			keep = append(keep, item)
		}
		if len(keep) < len(v) {
			var out any = keep
			return &out
		}
	}
	return nil
}

// deepCopy copies what JSON decodes: maps and lists anew, the rest as is.
func deepCopy(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = deepCopy(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = deepCopy(x)
		}
		return out
	}
	return v
}

// ValidName reports whether s is a valid entity name or namespace.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// KindOf answers the built-in kind s names, in any letter case, as Kinds
// names it.
func KindOf(s string) (string, bool) {
	for _, k := range Kinds {
		if strings.EqualFold(k, s) {
			return k, true
		}
	}
	return "", false
}

// KindList says kinds in words: "group", "group or user", "a, b or c".
func KindList(kinds []string) string {
	if len(kinds) < 2 {
		return strings.Join(kinds, "")
	}
	return strings.Join(kinds[:len(kinds)-1], ", ") + " or " + kinds[len(kinds)-1]
}

// ParseRef expands a full or short ref to a built-in kind's entity, as
// KindSet.ParseRef does for a set with the built-in kinds only.
func ParseRef(s, defKind string) (string, error) { return (*KindSet)(nil).ParseRef(s, defKind) }

// Decode turns one YAML document into an entity. It returns the entity
// (nil when the document cannot be loaded) and the problems found, by the
// kinds of the set: refs may name any of them.
func (s *KindSet) Decode(doc *yaml.Node) (*Entity, []string) {
	if doc.Kind != yaml.MappingNode {
		return nil, []string{"document is not a mapping"}
	}
	KeepTimestamps(doc)
	var raw struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name        string            `yaml:"name"`
			Namespace   string            `yaml:"namespace"`
			Title       string            `yaml:"title"`
			Description string            `yaml:"description"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
			Tags        []string          `yaml:"tags"`
			Access      any               `yaml:"access"`
			Links       any               `yaml:"links"`
		} `yaml:"metadata"`
		Spec any `yaml:"spec"`
	}
	if err := doc.Decode(&raw); err != nil {
		return nil, []string{"invalid entity: " + strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	var probs []string
	var group, kind string
	switch {
	case raw.APIVersion == "":
		probs = append(probs, "missing apiVersion")
	case raw.Kind == "":
		probs = append(probs, "missing kind")
	default:
		var problem string
		if group, kind, _, problem = s.kindOf(raw.APIVersion, raw.Kind); problem != "" {
			probs = append(probs, problem)
		}
	}
	knownKind := kind != ""
	name, ns := raw.Metadata.Name, raw.Metadata.Namespace
	if name == "" {
		probs = append(probs, "missing metadata.name")
	} else {
		if name != strings.ToLower(name) {
			probs = append(probs, fmt.Sprintf("metadata.name %q must be lowercase; using %q", name, strings.ToLower(name)))
			name = strings.ToLower(name)
		}
		if !nameRE.MatchString(name) {
			probs = append(probs, fmt.Sprintf("invalid metadata.name %q: want lowercase letters, digits, '.', '_' or '-', 1-64 characters, starting and ending with a letter or digit", name))
		}
	}
	if ns == "" {
		ns = "default"
	} else {
		if ns != strings.ToLower(ns) {
			probs = append(probs, fmt.Sprintf("metadata.namespace %q must be lowercase; using %q", ns, strings.ToLower(ns)))
			ns = strings.ToLower(ns)
		}
		if !nameRE.MatchString(ns) {
			probs = append(probs, fmt.Sprintf("invalid metadata.namespace %q", ns))
		}
	}
	// A secret written in the file is never loaded, so the catalog does
	// not show it, keep it in history or send it on.
	secrets := secretsIn(doc)
	probs = append(probs, secrets...)
	spec := map[string]any{}
	switch s := sanitize(raw.Spec).(type) {
	case nil:
	case map[string]any:
		spec = s
	default:
		probs = append(probs, "spec must be a mapping")
	}
	// Anything that stops the entity from being identified or stored drops it.
	if !knownKind || !nameRE.MatchString(name) || !nameRE.MatchString(ns) || len(secrets) > 0 || len(probs) > 0 && !recoverable(probs) {
		return nil, probs
	}
	e := &Entity{
		APIVersion: raw.APIVersion,
		Group:      group,
		Kind:       kind,
		Metadata: Metadata{
			Name: name, Namespace: ns, Title: raw.Metadata.Title, Description: raw.Metadata.Description,
			Labels: raw.Metadata.Labels, Annotations: raw.Metadata.Annotations, Tags: raw.Metadata.Tags,
			Access: sanitize(raw.Metadata.Access),
		},
		Spec: spec,
	}
	if e.Metadata.Labels == nil {
		e.Metadata.Labels = map[string]string{}
	}
	if e.Metadata.Annotations == nil {
		e.Metadata.Annotations = map[string]string{}
	}
	if e.Metadata.Tags == nil {
		e.Metadata.Tags = []string{}
	}
	links, linkProbs := decodeLinks(sanitize(raw.Metadata.Links))
	e.Metadata.Links = links
	probs = append(probs, linkProbs...)
	probs = append(probs, s.expandRefs(e, s.Fields(raw.APIVersion, raw.Kind))...)
	if check := specChecks[e.Kind]; check != nil && e.Group == CoreGroup {
		probs = append(probs, check(e.Spec)...)
	}
	probs = append(probs, s.checkSecretRefs(e)...)
	if e.Group == CoreGroup && slices.ContainsFunc(s.Fields(raw.APIVersion, raw.Kind), func(f RefField) bool { return f.Name == repositoriesField }) {
		probs = append(probs, checkRepositoryPaths(e.Spec)...)
	}
	if e.Group == CoreGroup {
		probs = append(probs, checkSecretPaths(e.Spec)...)
	}
	return e, probs
}

// specChecks check what a built-in kind's spec means, beyond its schema,
// with the code that reads it, so a spec its readers will not use is a
// problem wherever it is read. The entity loads all the same.
var specChecks = map[string]func(map[string]any) []string{
	"Environment": func(spec map[string]any) []string {
		what := "required"
		switch t, ok := spec["tier"]; {
		case ok && slices.Contains(Tiers, fmt.Sprint(t)):
			return nil
		case ok:
			what = strconv.Quote(fmt.Sprint(t)) + " is not a tier"
		}
		return []string{fmt.Sprintf("spec.tier: %s, one of %s; the environment has no tier until it is fixed", what, strings.Join(Tiers, ", "))}
	},
	"Repository":  checkRepository,
	"SecretStore": checkSecretStore,
	"Workflow":    checkWorkflow,
	"User":        profileTimezone,
	"Group":       profileTimezone,
	"Schedule": func(spec map[string]any) []string {
		var ps schedule.Problems
		if _, err := schedule.Parse(spec); !errors.As(err, &ps) {
			return nil
		}
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = "spec." + p.String() + "; the schedule is not used until it is fixed"
		}
		return out
	},
}

// profileTimezone checks a User's or Group's spec.profile.timezone, the
// zone what is sent to them is written in: an IANA zone, never an offset.
func profileTimezone(m map[string]any) []string {
	profile, _ := m["profile"].(map[string]any)
	tz, ok := profile["timezone"]
	if !ok {
		return nil
	}
	if s, _ := tz.(string); spec.CheckTimezone(s) == nil {
		return nil
	}
	return []string{fmt.Sprintf("spec.profile.timezone: %v is not an IANA time zone, such as Europe/Berlin or UTC; kigumi.yml's timezone is used until it is fixed", tz)}
}

// KeepTimestamps makes what YAML would read as a timestamp, such as an
// unquoted 2027-01-01, the text written, in n and every node under it:
// entities are JSON, which has no timestamps, and a date must not become a
// time in UTC. Decode does it to the document it is given, so whatever
// decodes it after, such as a schema check, reads the same; a catalog
// source does it before it turns a file's documents into JSON. A value
// tagged !!timestamp is left as asked.
func KeepTimestamps(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!timestamp" && n.Style&yaml.TaggedStyle == 0 {
		n.Tag = "!!str"
	}
	for _, c := range n.Content {
		KeepTimestamps(c)
	}
}

// recoverable reports whether every problem is one that still lets the
// entity load.
func recoverable(probs []string) bool {
	for _, p := range probs {
		if !strings.Contains(p, "must be lowercase") {
			return false
		}
	}
	return true
}

// expandRefs rewrites the ref fields of the spec, its kind's fields, to
// full refs and records the refs. A field with no usable ref is left as
// written.
func (s *KindSet) expandRefs(e *Entity, fields []RefField) []string {
	var probs []string
	for _, f := range fields {
		for _, site := range sitesOf(e.Spec, f.Name) {
			probs = append(probs, s.expandSite(e, f, site)...)
		}
	}
	return probs
}

// expandSite rewrites one place of a ref field to full refs and records
// them.
func (s *KindSet) expandSite(e *Entity, f RefField, site refSite) []string {
	var probs []string
	var in []any
	if f.List {
		l, ok := site.v.([]any)
		if !ok {
			return []string{fmt.Sprintf("spec.%s must be a list of refs", site.at)}
		}
		in = l
	} else {
		if _, ok := site.v.(string); !ok {
			return []string{fmt.Sprintf("spec.%s must be a string ref", site.at)}
		}
		in = []any{site.v}
	}
	out := make([]any, 0, len(in))
	bad := false
	for _, item := range in {
		str, ok := item.(string)
		if !ok {
			probs = append(probs, fmt.Sprintf("spec.%s: ref must be a string", site.at))
			bad = true
			continue
		}
		if slices.Contains(f.Literals, str) {
			out = append(out, str) // not a ref: no relation
			continue
		}
		ref, err := s.parseRef(str, f.DefaultKind, e.Group)
		if err != nil {
			probs = append(probs, fmt.Sprintf("spec.%s: %v", site.at, err))
			bad = true
			continue
		}
		if kind, _, _ := strings.Cut(ref, ":"); f.Allowed != nil && !slices.Contains(f.Allowed, kind) {
			probs = append(probs, fmt.Sprintf("spec.%s: %q refers to a kind %s; want %s", site.at, str, kind, KindList(f.Allowed)))
			bad = true
			continue
		}
		out = append(out, ref)
		e.Refs = append(e.Refs, Ref{site.at, f.Relation, f.Inverse, ref})
	}
	if bad && len(out) == 0 {
		return probs // leave the field as written
	}
	if f.List {
		site.set(out)
	} else {
		site.set(out[0])
	}
	return probs
}

const (
	maxLinks     = 50
	maxLinkTitle = 200
	maxLinkType  = 64
	maxLinkURL   = 2048
)

// LinkIcons are the icons a link may name: link, the default, and
// kigumi's other icons (spec.Icons).
var LinkIcons = append([]string{"link"}, slices.DeleteFunc(slices.Clone(spec.Icons), func(i string) bool { return i == "link" })...)

// decodeLinks reads metadata.links. A link that cannot be used is left out,
// and a field that cannot be is left empty; each with a problem, while the
// entity loads.
func decodeLinks(v any) ([]Link, []string) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, []string{"metadata.links must be a list"}
	}
	var (
		links []Link
		probs []string
	)
	if len(list) > maxLinks {
		probs = append(probs, fmt.Sprintf("metadata.links has %d links; using the first %d", len(list), maxLinks))
		list = list[:maxLinks]
	}
	for i, item := range list {
		at := fmt.Sprintf("metadata.links[%d]", i)
		m, ok := item.(map[string]any)
		if !ok {
			probs = append(probs, at+" must be a mapping")
			continue
		}
		field := func(key string) string {
			switch s := m[key].(type) {
			case nil:
				return ""
			case string:
				return strings.TrimSpace(s)
			default:
				probs = append(probs, fmt.Sprintf("%s.%s must be a string", at, key))
				return ""
			}
		}
		l := Link{URL: field("url"), Title: field("title"), Icon: field("icon"), Type: field("type")}
		if msg := CheckLinkURL(l.URL); msg != "" {
			probs = append(probs, at+".url "+msg)
			continue
		}
		if utf8.RuneCountInString(l.Title) > maxLinkTitle {
			probs = append(probs, fmt.Sprintf("%s.title is longer than %d characters", at, maxLinkTitle))
			l.Title = string([]rune(l.Title)[:maxLinkTitle])
		}
		if l.Icon != "" && !slices.Contains(LinkIcons, l.Icon) {
			probs = append(probs, fmt.Sprintf("%s.icon %q is not a kigumi icon; using link", at, l.Icon))
			l.Icon = ""
		}
		if utf8.RuneCountInString(l.Type) > maxLinkType {
			probs = append(probs, fmt.Sprintf("%s.type is longer than %d characters; left out", at, maxLinkType))
			l.Type = ""
		}
		links = append(links, l)
	}
	return links, probs
}

// CheckLinkURL says what is wrong with a link's URL, "" when nothing: it
// must be an absolute http or https URL, so a link cannot run script, and
// hold no credentials, which every reader of the entity would see.
func CheckLinkURL(s string) string {
	if s == "" {
		return "is missing"
	}
	if len(s) > maxLinkURL {
		return fmt.Sprintf("is longer than %d characters", maxLinkURL)
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "must be an http or https URL"
	}
	if u.User != nil {
		return "must not hold a user name or password"
	}
	return ""
}

// sanitize turns YAML-decoded values into JSON-encodable ones: maps with
// keys other than strings get string keys.
func sanitize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = sanitize(val)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = sanitize(val)
		}
		return m
	case []any:
		for i, val := range x {
			x[i] = sanitize(val)
		}
		return x
	}
	return v
}
