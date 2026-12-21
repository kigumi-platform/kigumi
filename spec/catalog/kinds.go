package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
)

// A kind is named by its group and its name, as Kubernetes names one: the
// built-in kinds are the core group's, kigumi, and every other kind is a
// group's that its plugin or organization owns, such as permission-rbac's
// Policy in rbac.kigumi. Two groups may both have a Policy. A document says
// its kind's group in its apiVersion, group/version: rbac.kigumi/v1. The
// core group's documents use kigumi/v1, or Backstage's apiVersions.
//
// A kind ref names a kind in refs and wherever a kind is chosen: the
// lowercased name for a built-in kind (component), the lowercased name and
// the group for any other (policy.rbac.kigumi). Refs a catalog answers
// always use these, so they never change with what else is installed. Refs
// written in files may leave the group out (policy:x): a built-in kind's
// name means the built-in kind, then a kind of the group of the schema or
// document it is written in, then the kind of the one loaded group that
// has it. So installing another group's kind of the same name never
// changes what a group's own schemas and documents mean.

// CoreGroup is the group of the built-in kinds.
const CoreGroup = "kigumi"

// coreAPIVersions are the apiVersions of the built-in kinds' documents.
var coreAPIVersions = []string{"kigumi/v1", "backstage.io/v1alpha1", "backstage.io/v1beta1"}

// CoreAPIVersions answers the apiVersions of the built-in kinds' documents.
func CoreAPIVersions() []string { return slices.Clone(coreAPIVersions) }

var (
	kindRE    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	groupRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	versionRE = regexp.MustCompile(`^v[1-9][0-9]*((alpha|beta)[1-9][0-9]*)?$`)
)

// KindRef answers the kind ref of a group's kind: component, or
// policy.rbac.kigumi.
func KindRef(group, kind string) string {
	if group == CoreGroup {
		return strings.ToLower(kind)
	}
	return strings.ToLower(kind) + "." + group
}

// KindRefOf answers the kind ref of the kind of documents with apiVersion
// and kind, as a catalog loaded them. No apiVersion is a built-in kind's.
func KindRefOf(apiVersion, kind string) string {
	if apiVersion == "" || slices.Contains(coreAPIVersions, apiVersion) {
		return KindRef(CoreGroup, kind)
	}
	group, _, _ := strings.Cut(apiVersion, "/")
	return KindRef(group, kind)
}

// RefOf answers the full ref of an entity: kindref:namespace/name.
func RefOf(group, kind, namespace, name string) string {
	return KindRef(group, kind) + ":" + namespace + "/" + name
}

// Kind is the schema of one version of a kind that is not built in, such
// as permission-rbac's Policy: a JSON Schema of its spec, in YAML or JSON,
// as kinds/<kind>.yml is for a built-in kind, naming the kind with x-kigumi-kind
// and its group and version with x-kigumi-api-version. It may use entity.yml's
// shared shapes by their URL, such as
// https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref, and its
// own $defs, and declare ref fields as a built-in kind does, with
// x-kigumi-default-kind, x-kigumi-allowed-kinds, x-kigumi-ref-literals, x-kigumi-relation and
// x-kigumi-inverse-relation. With x-kigumi-ref-targets it names the ref fields of other
// kinds that may name it too, beyond their x-kigumi-allowed-kinds: a Database may
// be what a component dependsOn. With x-kigumi-icon it names the icon that
// shows its entities, one of kigumi's (spec.Icons), such as shield. A
// field that names a secret refers to entity.yml's secretRef.
type Kind struct {
	Name    string     // such as Policy
	Group   string     // such as rbac.kigumi
	Version string     // such as v1
	Source  string     // where the schema came from, such as its file, for messages
	Fields  []RefField // its ref fields, kinds as written until NewKindSet resolves them
	// Targets are the ref fields, by the kind that has them as written,
	// that may name the kind: component: [dependsOn].
	Targets map[string][]string
	// Icon names the shell's icon for its entities, such as shield; none
	// for the catalog's default.
	Icon string
	// Secrets are where its spec names secrets by where they are kept,
	// entity.yml's secretRef, such as credentials.read.
	Secrets []string
	src     []byte
	// selectors are where its spec holds entity selectors (selectorPathsOf).
	selectors []string
}

// APIVersion answers the apiVersion of the kind's documents.
func (k Kind) APIVersion() string { return k.Group + "/" + k.Version }

// Ref answers the kind ref.
func (k Kind) Ref() string { return KindRef(k.Group, k.Name) }

func (k Kind) String() string {
	s := k.Name + " (" + k.APIVersion() + ")"
	if k.Source != "" {
		s += " from " + k.Source
	}
	return s
}

// selectorDef is the key of selector.yml in the bundle's $defs, for the
// extra kinds that refer to it.
const selectorDef = "Selector"

// defName is the kind's key in the bundle's $defs.
func (k Kind) defName() string { return k.Name + "." + k.Group + "." + k.Version }

// unprefixed are kigumi's schema keywords as they were before they took
// the x-kigumi- prefix that keeps them apart from other tools' x- keys. A
// schema that still uses one is refused, not read without its relations.
var unprefixed = []string{"x-kind", "x-api-version", "x-default-kind", "x-allowed-kinds", "x-ref-literals",
	"x-relation", "x-inverse-relation", "x-ref-targets", "x-doc-type"}

// oldKeys answers the unprefixed keywords n uses, at any depth.
func oldKeys(n *yaml.Node, found map[string]bool) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i].Value; slices.Contains(unprefixed, k) {
				found[k] = true
			}
		}
	}
	for _, c := range n.Content {
		oldKeys(c, found)
	}
}

// ParseKind reads the schema of one version of a kind that is not built in.
func ParseKind(b []byte) (Kind, error) {
	var root yaml.Node
	if yaml.Unmarshal(b, &root) == nil {
		found := map[string]bool{}
		oldKeys(&root, found)
		if len(found) > 0 {
			var msgs []string
			for _, k := range slices.Sorted(maps.Keys(found)) {
				msgs = append(msgs, k+" is now x-kigumi-"+strings.TrimPrefix(k, "x-"))
			}
			return Kind{}, fmt.Errorf("the schema uses kigumi's keywords by their old names: %s", strings.Join(msgs, ", "))
		}
	}
	k := Kind{src: b}
	s, err := k.schema()
	if err != nil {
		return Kind{}, err
	}
	name, _ := s["x-kigumi-kind"].(string)
	switch {
	case name == "":
		return Kind{}, errors.New("no x-kigumi-kind: name the kind the schema is for, such as x-kigumi-kind: Policy")
	case !kindRE.MatchString(name):
		return Kind{}, fmt.Errorf("x-kigumi-kind %q: want a name such as Policy (letters and digits, starting with a capital)", name)
	}
	av, _ := s["x-kigumi-api-version"].(string)
	group, version, _ := strings.Cut(av, "/")
	switch {
	case av == "":
		return Kind{}, fmt.Errorf("x-kigumi-kind %s: no x-kigumi-api-version: name the group that owns the kind and the version of this schema, such as x-kigumi-api-version: rbac.kigumi/v1", name)
	case slices.Contains(coreAPIVersions, av) || group == CoreGroup:
		return Kind{}, fmt.Errorf("x-kigumi-kind %s: x-kigumi-api-version %s is the built-in kinds'; name the group of the plugin or organization that owns the kind, such as rbac.kigumi or acme.com", name, av)
	case !groupRE.MatchString(group):
		return Kind{}, fmt.Errorf("x-kigumi-kind %s: x-kigumi-api-version %q: want a group as a lowercase DNS name with at least one dot, such as rbac.kigumi or acme.com, then a version", name, av)
	case !versionRE.MatchString(version):
		return Kind{}, fmt.Errorf("x-kigumi-kind %s: x-kigumi-api-version %q: want a version such as v1, v2beta1 or v1alpha1 after the group", name, av)
	}
	k.Name, k.Group, k.Version = name, group, version
	var bad []string
	refs(s, func(ref string) string {
		if !strings.HasPrefix(ref, EntityURL+"#/") && !strings.HasPrefix(ref, "#/") && ref != SelectorURL {
			bad = append(bad, ref)
		}
		return ref
	})
	if len(bad) > 0 {
		return Kind{}, fmt.Errorf("%s: $ref %s: refer to the schema's own $defs (#/$defs/...), to entity.yml's (%s#/$defs/...) or to the entity selector (%s)", k, strings.Join(bad, ", "), EntityURL, SelectorURL)
	}
	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil || len(node.Content) == 0 {
		return Kind{}, fmt.Errorf("%s: cannot read its schema", k)
	}
	if k.Fields, err = refFieldsOf(k.Ref(), node.Content[0]); err != nil {
		return Kind{}, fmt.Errorf("%s: %w", k, err)
	}
	k.selectors = selectorPathsOf(node.Content[0], func(ref string) bool { return ref == SelectorURL })
	for _, f := range secretRefsIn(k.Ref(), node.Content[0], node.Content[0], "", nil) {
		k.Secrets = append(k.Secrets, f.Name)
	}
	if t := get(node.Content[0], "x-kigumi-icon"); t != nil {
		if t.Kind != yaml.ScalarNode || !slices.Contains(spec.Icons, t.Value) {
			return Kind{}, fmt.Errorf("%s: x-kigumi-icon: want one of kigumi's icons (%s)", k, strings.Join(spec.Icons, ", "))
		}
		k.Icon = t.Value
	}
	if t := get(node.Content[0], "x-kigumi-ref-targets"); t != nil {
		if err := t.Decode(&k.Targets); err != nil {
			return Kind{}, fmt.Errorf("%s: x-kigumi-ref-targets: want the ref fields of each kind that may name it, such as {component: [dependsOn]}", k)
		}
	}
	return k, nil
}

// schema reads the kind's schema afresh, for Bundle to change.
func (k Kind) schema() (map[string]any, error) {
	var v any
	if err := yaml.Unmarshal(k.src, &v); err != nil {
		return nil, err
	}
	m, ok := normalize(v).(map[string]any)
	if !ok {
		return nil, errors.New("not a mapping")
	}
	delete(m, "$schema")
	delete(m, "$id")
	return m, nil
}

// KindSet is the kinds a catalog loads: the built-in ones and the extra
// kinds given, which reads documents, refs and kind names by them. A nil
// KindSet has the built-in kinds only.
type KindSet struct {
	extra []Kind
	// builtin are the built-in kinds' ref fields, with the extra kinds
	// they may name by the extra kinds' x-kigumi-ref-targets.
	builtin []RefField
}

// NewKindSet makes the set of the built-in kinds and extra, checking that
// no version of a kind is given twice and that the kinds the extra kinds'
// ref fields name are loaded, and resolving those to kind refs.
func NewKindSet(extra ...Kind) (*KindSet, error) {
	s := &KindSet{}
	for _, k := range extra {
		if i := slices.IndexFunc(s.extra, func(x Kind) bool {
			return x.Group == k.Group && x.Version == k.Version && strings.EqualFold(x.Name, k.Name)
		}); i >= 0 {
			return nil, fmt.Errorf("two schemas for %s: %s and %s", k.Name+" "+k.APIVersion(), sourceOf(s.extra[i]), sourceOf(k))
		}
		s.extra = append(s.extra, k)
	}
	for i := range s.extra {
		k := &s.extra[i]
		k.Fields = slices.Clone(k.Fields)
		for j := range k.Fields {
			f := &k.Fields[j]
			var err error
			if f.DefaultKind, err = s.resolveKind(f.DefaultKind, k.Group); err != nil {
				return nil, fmt.Errorf("%s: spec.%s: x-kigumi-default-kind: %v", *k, f.Name, err)
			}
			allowed := make([]string, len(f.Allowed))
			for n, a := range f.Allowed {
				if allowed[n], err = s.resolveKind(a, k.Group); err != nil {
					return nil, fmt.Errorf("%s: spec.%s: x-kigumi-allowed-kinds: %v", *k, f.Name, err)
				}
			}
			if f.Allowed != nil {
				f.Allowed = allowed
			}
			if err := f.check(); err != nil {
				return nil, fmt.Errorf("%s: %v", *k, err)
			}
		}
	}
	s.builtin = slices.Clone(RefFields)
	for _, k := range s.extra {
		for _, kind := range slices.Sorted(maps.Keys(k.Targets)) {
			kref, err := s.resolveKind(kind, k.Group)
			if err != nil {
				return nil, fmt.Errorf("%s: x-kigumi-ref-targets: %v", k, err)
			}
			for _, name := range k.Targets[kind] {
				if err := s.target(kref, name, k.Ref()); err != nil {
					return nil, fmt.Errorf("%s: x-kigumi-ref-targets: %v", k, err)
				}
			}
		}
	}
	return s, nil
}

// target lets the ref field name of the kind kref, in each version of the
// kind that has it, name the kind target too.
func (s *KindSet) target(kref, name, target string) error {
	var fields []*RefField
	for i := range s.builtin {
		if f := &s.builtin[i]; f.Kind == kref && f.Name == name {
			fields = append(fields, f)
		}
	}
	for i := range s.extra {
		for j := range s.extra[i].Fields {
			if f := &s.extra[i].Fields[j]; f.Kind == kref && f.Name == name {
				fields = append(fields, f)
			}
		}
	}
	if len(fields) == 0 {
		return fmt.Errorf("%s has no ref field spec.%s", kref, name)
	}
	for _, f := range fields {
		if f.Allowed == nil {
			return fmt.Errorf("%s's spec.%s may name any kind already", kref, name)
		}
		if !slices.Contains(f.Allowed, target) {
			f.Allowed = append(slices.Clone(f.Allowed), target)
		}
	}
	return nil
}

func sourceOf(k Kind) string {
	if k.Source != "" {
		return k.Source
	}
	return "a schema"
}

// Extra answers the extra kinds, in the order given.
func (s *KindSet) Extra() []Kind {
	if s == nil {
		return nil
	}
	return s.extra
}

// ResolveKind answers the kind ref of a kind name as written, in any
// letter case: component, policy (when one loaded group has a Policy), or
// policy.rbac.kigumi.
func (s *KindSet) ResolveKind(name string) (string, error) { return s.resolveKind(name, "") }

// resolveKind is ResolveKind for a name written in a schema or document of
// group: a kind of the group comes before other groups'.
func (s *KindSet) resolveKind(name, in string) (string, error) {
	tok := strings.ToLower(strings.TrimSpace(name))
	kind, group, qualified := strings.Cut(tok, ".")
	if !qualified || group == CoreGroup {
		if k, ok := KindOf(kind); ok {
			return strings.ToLower(k), nil
		}
		if qualified {
			return "", fmt.Errorf("unknown kind %q: %s has no kind %s", name, CoreGroup, kind)
		}
	}
	if !qualified && slices.ContainsFunc(s.Extra(), func(k Kind) bool { return k.Group == in && strings.ToLower(k.Name) == kind }) {
		return kind + "." + in, nil
	}
	var groups []string
	for _, k := range s.Extra() {
		if strings.ToLower(k.Name) == kind && (!qualified || k.Group == group) && !slices.Contains(groups, k.Group) {
			groups = append(groups, k.Group)
		}
	}
	switch len(groups) {
	case 0:
		return "", fmt.Errorf("unknown kind %q", name)
	case 1:
		return kind + "." + groups[0], nil
	}
	var choices []string
	for _, g := range groups {
		choices = append(choices, kind+"."+g)
	}
	return "", fmt.Errorf("kind %q is in %d groups: write %s", name, len(groups), KindList(choices))
}

// ParseRef expands a full or short entity ref to kindref:namespace/name.
// defKind, a kind ref, is the kind of a ref that names none.
func (s *KindSet) ParseRef(ref, defKind string) (string, error) { return s.parseRef(ref, defKind, "") }

// parseRef is ParseRef for a ref written in a document of group in.
func (s *KindSet) parseRef(ref, defKind, in string) (string, error) {
	orig := ref
	ref = strings.ToLower(strings.TrimSpace(ref))
	kind, ns := defKind, "default"
	if i := strings.Index(ref, ":"); i >= 0 {
		kind, ref = ref[:i], ref[i+1:]
	}
	if i := strings.Index(ref, "/"); i >= 0 {
		ns, ref = ref[:i], ref[i+1:]
	}
	kref, err := s.resolveKind(kind, in)
	if err != nil {
		return "", fmt.Errorf("invalid ref %q: %v", orig, err)
	}
	if !nameRE.MatchString(ns) || !nameRE.MatchString(ref) {
		return "", fmt.Errorf("invalid ref %q: want [kind:][namespace/]name", orig)
	}
	return kref + ":" + ns + "/" + ref, nil
}

// kindOf finds the kind of a document by its apiVersion and kind: its
// group, its name as the kind names itself, and the extra kind (nil for a
// built-in one). problem says why there is none.
func (s *KindSet) kindOf(apiVersion, kind string) (group, name string, x *Kind, problem string) {
	if slices.Contains(coreAPIVersions, apiVersion) {
		if k, ok := KindOf(kind); ok {
			return CoreGroup, k, nil, ""
		}
		for _, k := range s.Extra() {
			if strings.EqualFold(k.Name, kind) {
				return "", "", nil, fmt.Sprintf("unknown kind %q in %s: %s is %s's, so its documents say apiVersion: %s", kind, apiVersion, k.Name, k.Group, k.APIVersion())
			}
		}
		return "", "", nil, fmt.Sprintf("unknown kind %q", kind)
	}
	group, _, _ = strings.Cut(apiVersion, "/")
	var versions []string
	for i, k := range s.Extra() {
		if k.Group != group || !strings.EqualFold(k.Name, kind) {
			continue
		}
		if k.APIVersion() == apiVersion {
			return k.Group, k.Name, &s.extra[i], ""
		}
		versions = append(versions, k.APIVersion())
	}
	if len(versions) > 0 {
		return "", "", nil, fmt.Sprintf("unsupported apiVersion %q for %s: want %s", apiVersion, kind, KindList(versions))
	}
	if slices.ContainsFunc(s.Extra(), func(k Kind) bool { return k.Group == group }) {
		return "", "", nil, fmt.Sprintf("unknown kind %q in %s", kind, group)
	}
	return "", "", nil, fmt.Sprintf("unsupported apiVersion %q", apiVersion)
}

// Fields answers the ref fields of the kind of documents with apiVersion
// and kind.
func (s *KindSet) Fields(apiVersion, kind string) []RefField {
	group, name, x, problem := s.kindOf(apiVersion, kind)
	switch {
	case problem != "":
		return nil
	case x != nil:
		return x.Fields
	}
	builtin := RefFields
	if s != nil {
		builtin = s.builtin
	}
	var out []RefField
	for _, f := range builtin {
		if f.Kind == KindRef(group, name) {
			out = append(out, f)
		}
	}
	return out
}

// Compile compiles the Bundle, so what checks entities here is what an
// editor given the bundle checks.
func (s *KindSet) Compile() (*Schema, error) {
	b, err := s.Bundle("")
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	if err := c.AddResource(EntityURL, doc); err != nil {
		return nil, err
	}
	sch, err := c.Compile(EntityURL)
	if err != nil {
		return nil, err
	}
	return &Schema{sch}, nil
}

// Bundle is the entity schema as one JSON document, for editors and any
// tool that wants a single file: entity.yml with each kind's schema under
// $defs (#/$defs/Component; #/$defs/Policy.rbac.kigumi.v1 for a version of
// an extra kind), chosen by apiVersion and kind, and every $ref local.
// With kind, a kind name as ResolveKind takes it, it is the schema of that
// kind's entities only, every version of it: apiVersion and kind fixed to
// it and the other kinds left out.
func (s *KindSet) Bundle(kind string) ([]byte, error) {
	only := ""
	if kind != "" {
		var err error
		if only, err = s.ResolveKind(kind); err != nil {
			var names []string
			for _, k := range Kinds {
				names = append(names, k)
			}
			for _, k := range s.Extra() {
				if !slices.Contains(names, k.Ref()) {
					names = append(names, k.Ref())
				}
			}
			return nil, fmt.Errorf("%v: want one of %s", err, strings.Join(names, ", "))
		}
	}
	entity, err := schemaMap("entity.yml")
	if err != nil {
		return nil, err
	}
	delete(entity, "$id")
	// entity.yml names each kind's schema by its file.
	var bad []string
	refs(entity, func(ref string) string {
		name, ok := strings.CutPrefix(ref, "kinds/")
		if !ok {
			return ref
		}
		kind, known := KindOf(strings.TrimSuffix(name, ".yml"))
		if !known {
			bad = append(bad, ref)
		}
		return "#/$defs/" + kind
	})
	defs, _ := entity["$defs"].(map[string]any)
	add := func(name string, s map[string]any) error {
		if _, taken := defs[name]; taken {
			return fmt.Errorf("entity.yml $defs has %s, the name of a kind", name)
		}
		defs[name] = s
		return nil
	}
	selector := false
	for _, k := range Kinds {
		s, err := schemaMap("kinds/" + strings.ToLower(k) + ".yml")
		if err != nil {
			return nil, err
		}
		delete(s, "$schema")
		delete(s, "$id")
		// A kind's refs are to entity.yml's $defs, to the entity selector or
		// to its own.
		refs(s, func(ref string) string {
			if ref == "../selector.yml" {
				selector = true
				return "#/$defs/" + selectorDef
			}
			if after, ok := strings.CutPrefix(ref, "../entity.yml#"); ok {
				return "#" + after
			}
			if after, ok := strings.CutPrefix(ref, "#/"); ok {
				return "#/$defs/" + k + "/" + after
			}
			return ref
		})
		if err := add(k, s); err != nil {
			return nil, err
		}
	}
	// The built-in kinds' if/then apply to the core group's documents only,
	// as another group may have a kind of the same name.
	all, _ := entity["allOf"].([]any)
	for _, c := range all {
		cond, _ := c.(map[string]any)
		if p, _ := cond["if"].(map[string]any); p != nil {
			props, _ := p["properties"].(map[string]any)
			if props["kind"] != nil {
				props["apiVersion"] = map[string]any{"enum": toAny(coreAPIVersions)}
				p["required"] = []any{"apiVersion", "kind"}
			}
		}
	}
	apiVersions := slices.Clone(coreAPIVersions)
	for _, x := range s.Extra() {
		sch, err := x.schema()
		if err != nil {
			return nil, err
		}
		delete(sch, "x-kigumi-api-version")
		// An extra kind's refs are to entity.yml's $defs, by URL, to the
		// entity selector, or to its own.
		def := x.defName()
		refs(sch, func(ref string) string {
			if ref == SelectorURL {
				selector = true
				return "#/$defs/" + selectorDef
			}
			if after, ok := strings.CutPrefix(ref, EntityURL+"#"); ok {
				return "#" + after
			}
			if after, ok := strings.CutPrefix(ref, "#/"); ok {
				return "#/$defs/" + def + "/" + after
			}
			return ref
		})
		if err := add(def, sch); err != nil {
			return nil, err
		}
		all = append(all, map[string]any{
			"if": map[string]any{"properties": map[string]any{
				"apiVersion": map[string]any{"const": x.APIVersion()},
				"kind":       map[string]any{"const": x.Name},
			}, "required": []any{"apiVersion", "kind"}},
			"then": map[string]any{"properties": map[string]any{"spec": map[string]any{"$ref": "#/$defs/" + def}}},
		})
		if !slices.Contains(apiVersions, x.APIVersion()) {
			apiVersions = append(apiVersions, x.APIVersion())
		}
	}
	if selector {
		sel, err := schemaMap("selector.yml")
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"$schema", "$id", "title", "examples"} {
			delete(sel, k)
		}
		// The selector's own refs: its $defs, and itself for not.
		refs(sel, func(ref string) string {
			if ref == "#" {
				return "#/$defs/" + selectorDef
			}
			if after, ok := strings.CutPrefix(ref, "#/"); ok {
				return "#/$defs/" + selectorDef + "/" + after
			}
			return ref
		})
		if err := add(selectorDef, sel); err != nil {
			return nil, err
		}
	}
	entity["allOf"] = all
	props, _ := entity["properties"].(map[string]any)
	av, _ := props["apiVersion"].(map[string]any)
	if av == nil {
		return nil, errors.New("entity.yml has no properties.apiVersion")
	}
	av["enum"] = toAny(apiVersions)
	refs(entity, func(ref string) string {
		if !strings.HasPrefix(ref, "#/") {
			bad = append(bad, ref)
		}
		return ref
	})
	if len(bad) > 0 {
		return nil, fmt.Errorf("refs the bundle cannot resolve: %s", strings.Join(bad, ", "))
	}
	if only != "" {
		if err := s.narrow(entity, only); err != nil {
			return nil, err
		}
	}
	return json.MarshalIndent(entity, "", "  ")
}

// narrow makes the bundle entity the schema of one kind's entities, kref:
// apiVersion and kind are that kind's, only its if/then are kept and the
// other kinds' $defs go.
func (s *KindSet) narrow(entity map[string]any, kref string) error {
	name, label, defs, apiVersions := "", "", []string{}, []string{}
	if k, ok := KindOf(kref); ok {
		name, label, defs, apiVersions = k, k, []string{k}, coreAPIVersions
	}
	for _, x := range s.Extra() {
		if x.Ref() == kref {
			name, label = x.Name, x.Name+" ("+x.Group+")"
			defs, apiVersions = append(defs, x.defName()), append(apiVersions, x.APIVersion())
		}
	}
	entity["title"] = fmt.Sprintf("%v: %s", entity["title"], label)
	props, _ := entity["properties"].(map[string]any)
	if props["kind"] == nil || props["apiVersion"] == nil {
		return errors.New("entity.yml has no properties.kind or properties.apiVersion")
	}
	props["kind"] = map[string]any{"description": "Must be `" + name + "`: this schema is for " + label + " entities only.", "const": name}
	props["apiVersion"] = map[string]any{"description": "One of the apiVersions of " + label + ".", "enum": toAny(apiVersions)}
	all, _ := entity["allOf"].([]any)
	var keep []any
	found := 0
	for _, c := range all {
		cond, _ := c.(map[string]any)
		then, _ := cond["then"].(map[string]any)
		tp, _ := then["properties"].(map[string]any)
		spec, _ := tp["spec"].(map[string]any)
		if target, _ := spec["$ref"].(string); target != "" {
			if !slices.Contains(defs, strings.TrimPrefix(target, "#/$defs/")) {
				continue
			}
			found++
		}
		keep = append(keep, c)
	}
	if found != len(defs) {
		return fmt.Errorf("entity.yml has no if/then for %s", kref)
	}
	entity["allOf"] = keep
	all2, _ := entity["$defs"].(map[string]any)
	for _, k := range Kinds {
		if !slices.Contains(defs, k) {
			delete(all2, k)
		}
	}
	for _, x := range s.Extra() {
		if !slices.Contains(defs, x.defName()) {
			delete(all2, x.defName())
		}
	}
	// The selector stays when a kind that is left refers to it.
	if sel, ok := all2[selectorDef]; ok {
		delete(all2, selectorDef)
		if b, err := json.Marshal(entity); err != nil {
			return err
		} else if strings.Contains(string(b), `"#/$defs/`+selectorDef+`"`) {
			all2[selectorDef] = sel
		}
	}
	return nil
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
