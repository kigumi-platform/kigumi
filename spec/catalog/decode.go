package catalog

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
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
	Kind       string // as Kinds names it, or as extraKinds does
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
	Field    string // spec field, such as owner
	Relation string // from the entity to Target, such as ownedBy
	Inverse  string // from Target back, such as ownerOf
	Target   string // full ref
}

// RefOf answers the full ref of an entity: kind:namespace/name, with the
// kind lowercased.
func RefOf(kind, namespace, name string) string {
	return strings.ToLower(kind) + ":" + namespace + "/" + name
}

// RefField is a spec field that holds refs, as a kind's schema says.
type RefField struct {
	Kind        string // the kind whose spec has it, such as Component
	Name        string
	List        bool     // a list of refs, else one ref
	DefaultKind string   // the kind of a ref that names none, lowercase
	Allowed     []string // the kinds its refs may name, lowercase; nil for any
	Literals    []string // values it may hold that are not refs, such as "*", kept as written
	Relation    string
	Inverse     string
}

// Kinds are the built-in kinds, as entity.yml names them.
var Kinds []string

// RefFields are the ref fields of every built-in kind, from the kinds'
// schemas (x-default-kind, x-allowed-kinds, x-relation and
// x-inverse-relation), in Kinds order, then as each schema lists them.
var RefFields []RefField

func init() {
	entity, err := load("entity.yml")
	if err != nil {
		panic(err)
	}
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
		fields, err := refFieldsOf(k, file)
		if err != nil {
			panic(fmt.Sprintf("kinds/%s.yml: %v", strings.ToLower(k), err))
		}
		RefFields = append(RefFields, fields...)
	}
}

// FieldsOf answers the ref fields of a kind, as named: a built-in kind's or
// one of extra's.
func FieldsOf(kind string, extra []Kind) []RefField {
	if _, ok := KindOf(kind); ok {
		var out []RefField
		for _, f := range RefFields {
			if f.Kind == kind {
				out = append(out, f)
			}
		}
		return out
	}
	for _, k := range extra {
		if k.Name == kind {
			return k.Fields
		}
	}
	return nil
}

// refFieldsOf reads the ref fields of kind from its schema: the properties
// with x-default-kind, a list when they are an array or refs.
func refFieldsOf(kind string, schema *yaml.Node) ([]RefField, error) {
	var out []RefField
	props := get(schema, "properties")
	if props == nil {
		return nil, nil
	}
	for i := 0; i+1 < len(props.Content); i += 2 {
		p := props.Content[i+1]
		def := str(get(p, "x-default-kind"))
		if def == "" {
			continue
		}
		f := RefField{
			Kind: kind, Name: props.Content[i].Value,
			List:        strings.HasSuffix(str(get(p, "$ref")), "/refs") || str(get(p, "type")) == "array",
			DefaultKind: def, Relation: str(get(p, "x-relation")), Inverse: str(get(p, "x-inverse-relation")),
		}
		if a := get(p, "x-allowed-kinds"); a != nil {
			if err := a.Decode(&f.Allowed); err != nil {
				return nil, fmt.Errorf("%s: x-allowed-kinds: %v", f.Name, err)
			}
		}
		if l := get(p, "x-ref-literals"); l != nil {
			if err := l.Decode(&f.Literals); err != nil {
				return nil, fmt.Errorf("%s: x-ref-literals: %v", f.Name, err)
			}
			for _, s := range f.Literals {
				// A literal that reads as a ref would be one or the other by accident.
				if _, err := ParseRef(s, "group"); err == nil || s == "" || strings.Contains(s, ":") {
					return nil, fmt.Errorf("%s: x-ref-literals: %q reads as a ref; a literal must not, such as \"*\"", f.Name, s)
				}
			}
		}
		if f.Relation == "" || f.Inverse == "" {
			return nil, fmt.Errorf("%s: a ref field needs x-relation and x-inverse-relation as well as x-default-kind", f.Name)
		}
		if f.Allowed != nil && !slices.Contains(f.Allowed, f.DefaultKind) {
			return nil, fmt.Errorf("%s: x-default-kind %s is not in x-allowed-kinds", f.Name, f.DefaultKind)
		}
		out = append(out, f)
	}
	return out, nil
}

var (
	nameRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	apiVersions = map[string]bool{"kigumi/v1": true, "backstage.io/v1alpha1": true, "backstage.io/v1beta1": true}
)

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

// ParseRef expands a full or short entity ref to kind:namespace/name.
// defKind is the kind of a ref that names none. The kind must be built in.
func ParseRef(s, defKind string) (string, error) { return parseRef(s, defKind, nil) }

// parseRef is ParseRef taking the kinds of extra as well.
func parseRef(s, defKind string, extra []Kind) (string, error) {
	orig := s
	s = strings.ToLower(strings.TrimSpace(s))
	kind, ns := defKind, "default"
	if i := strings.Index(s, ":"); i >= 0 {
		kind, s = s[:i], s[i+1:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		ns, s = s[:i], s[i+1:]
	}
	if _, ok := KindOf(kind); !ok && !slices.ContainsFunc(extra, func(k Kind) bool { return strings.EqualFold(k.Name, kind) }) {
		return "", fmt.Errorf("invalid ref %q: unknown kind %q", orig, kind)
	}
	if !nameRE.MatchString(ns) || !nameRE.MatchString(s) {
		return "", fmt.Errorf("invalid ref %q: want [kind:][namespace/]name", orig)
	}
	return kind + ":" + ns + "/" + s, nil
}

// Decode turns one YAML document into an entity. It returns the entity
// (nil when the document cannot be loaded) and the problems found. extra
// are the kinds loaded as well as the built-in ones: their ref fields are
// expanded as a built-in kind's, and refs may name them.
func Decode(doc *yaml.Node, extra []Kind) (*Entity, []string) {
	if doc.Kind != yaml.MappingNode {
		return nil, []string{"document is not a mapping"}
	}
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
	if raw.APIVersion == "" {
		probs = append(probs, "missing apiVersion")
	} else if !apiVersions[raw.APIVersion] {
		probs = append(probs, fmt.Sprintf("unsupported apiVersion %q", raw.APIVersion))
	}
	kind, knownKind := KindOf(raw.Kind)
	if !knownKind {
		for _, k := range extra {
			if strings.EqualFold(k.Name, raw.Kind) {
				kind, knownKind = k.Name, true
			}
		}
	}
	if raw.Kind == "" {
		probs = append(probs, "missing kind")
	} else if !knownKind {
		probs = append(probs, fmt.Sprintf("unknown kind %q", raw.Kind))
	}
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
	spec := map[string]any{}
	switch s := sanitize(raw.Spec).(type) {
	case nil:
	case map[string]any:
		spec = s
	default:
		probs = append(probs, "spec must be a mapping")
	}
	// Anything that stops the entity from being identified or stored drops it.
	if raw.APIVersion == "" || !apiVersions[raw.APIVersion] || !knownKind || !nameRE.MatchString(name) || !nameRE.MatchString(ns) || len(probs) > 0 && !recoverable(probs) {
		return nil, probs
	}
	e := &Entity{
		APIVersion: raw.APIVersion,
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
	probs = append(probs, e.expandRefs(FieldsOf(kind, extra), extra)...)
	return e, probs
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
func (e *Entity) expandRefs(fields []RefField, extra []Kind) []string {
	var probs []string
	for _, f := range fields {
		v, ok := e.Spec[f.Name]
		if !ok || v == nil {
			continue
		}
		var in []any
		if f.List {
			l, ok := v.([]any)
			if !ok {
				probs = append(probs, fmt.Sprintf("spec.%s must be a list of refs", f.Name))
				continue
			}
			in = l
		} else {
			if _, ok := v.(string); !ok {
				probs = append(probs, fmt.Sprintf("spec.%s must be a string ref", f.Name))
				continue
			}
			in = []any{v}
		}
		out := make([]any, 0, len(in))
		bad := false
		for _, item := range in {
			s, ok := item.(string)
			if !ok {
				probs = append(probs, fmt.Sprintf("spec.%s: ref must be a string", f.Name))
				bad = true
				continue
			}
			if slices.Contains(f.Literals, s) {
				out = append(out, s) // not a ref: no relation
				continue
			}
			ref, err := parseRef(s, f.DefaultKind, extra)
			if err != nil {
				probs = append(probs, fmt.Sprintf("spec.%s: %v", f.Name, err))
				bad = true
				continue
			}
			if kind, _, _ := strings.Cut(ref, ":"); f.Allowed != nil && !slices.Contains(f.Allowed, kind) {
				probs = append(probs, fmt.Sprintf("spec.%s: %q refers to a kind %s; want %s", f.Name, s, kind, KindList(f.Allowed)))
				bad = true
				continue
			}
			out = append(out, ref)
			e.Refs = append(e.Refs, Ref{f.Name, f.Relation, f.Inverse, ref})
		}
		if bad && len(out) == 0 {
			continue // leave the field as written
		}
		if f.List {
			e.Spec[f.Name] = out
		} else {
			e.Spec[f.Name] = out[0]
		}
	}
	return probs
}

const (
	maxLinks     = 50
	maxLinkTitle = 200
	maxLinkType  = 64
	maxLinkURL   = 2048
)

// LinkIcons are the icons a link may name: kigumi's nav icons and link,
// the default.
var LinkIcons = []string{"link", "home", "list", "shield", "users", "user", "settings", "box", "book", "code",
	"database", "git-branch", "rocket", "chart", "key", "lock", "search", "server", "cloud", "file", "layers"}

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
