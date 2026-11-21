package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// SelectorURL is the $id of selector.yml.
const SelectorURL = base + "selector.yml"

// CompileSelector compiles selector.yml, the schema of an entity selector:
// the one description of a set of entities that every plugin and page that
// picks entities takes. Validate checks a selector as YAML or JSON decodes
// it.
func CompileSelector() (*Schema, error) {
	m, err := schemaMap("selector.yml")
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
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
	if err := c.AddResource(SelectorURL, doc); err != nil {
		return nil, err
	}
	sch, err := c.Compile(SelectorURL)
	if err != nil {
		return nil, err
	}
	return &Schema{sch}, nil
}

// A kind's spec may hold entity selectors, such as a Workflow's targets. The
// selector's schema checks them, except for what only the kinds the catalog
// loads can tell: a kind a selector names that it does not load, or that is
// of several groups, selects nothing.

// selectorKindRE is selector.yml's pattern of a kind; a kind that does not
// match it is the schema's to report.
var selectorKindRE = func() *regexp.Regexp {
	m, err := schemaMap("selector.yml")
	if err != nil {
		panic(err)
	}
	defs, _ := m["$defs"].(map[string]any)
	kind, _ := defs["kind"].(map[string]any)
	p, _ := kind["pattern"].(string)
	return regexp.MustCompile(p)
}()

// builtinSelectors are where each built-in kind's spec holds selectors, by
// kind ref, as selectorPathsOf finds them; set at init.
var builtinSelectors = map[string][]string{}

// selectorPathsOf reads where a kind's spec holds entity selectors from its
// schema, the properties whose schema is selector.yml (isSelector says of a
// $ref), as refFieldsOf reads its ref fields: paths such as targets[] (each
// item of a list) or fields.*.entity (* is any key of a mapping), at any
// depth, through allOf, anyOf and oneOf and the schema's own $defs.
func selectorPathsOf(schema *yaml.Node, isSelector func(ref string) bool) []string {
	var out []string
	var walk func(obj *yaml.Node, at string, seen []string)
	walk = func(obj *yaml.Node, at string, seen []string) {
		if obj == nil || obj.Kind != yaml.MappingNode {
			return
		}
		if isSelector(str(get(obj, "$ref"))) {
			if !slices.Contains(out, at) {
				out = append(out, at)
			}
			return
		}
		if def, deeper, ok := localDef(schema, obj, seen); !ok {
			return
		} else if def != obj {
			walk(def, at, deeper)
			return
		}
		join := func(name string) string {
			if at == "" {
				return name
			}
			return at + "." + name
		}
		for _, k := range []string{"allOf", "anyOf", "oneOf"} {
			if l := get(obj, k); l != nil {
				for _, c := range l.Content {
					walk(c, at, seen)
				}
			}
		}
		if props := get(obj, "properties"); props != nil {
			for i := 0; i+1 < len(props.Content); i += 2 {
				walk(props.Content[i+1], join(props.Content[i].Value), seen)
			}
		}
		walk(get(obj, "additionalProperties"), join("*"), seen)
		if at != "" {
			walk(get(obj, "items"), at+"[]", seen)
		}
	}
	walk(schema, "", nil)
	return out
}

// CheckSelector says which kinds an entity selector, as YAML or JSON
// decodes it, names that the catalog does not load, or that are of several
// groups: the catalog resolves a kind so, and the selector selects nothing
// of one it cannot. Paths are in the selector, such as kinds[1] or
// not[0].kinds[0]. The rest is selector.yml's to check.
func (s *KindSet) CheckSelector(sel any) []Problem {
	m, ok := normalize(sel).(map[string]any)
	if !ok {
		return nil
	}
	out := s.selectorKinds(m, "")
	nots, _ := m["not"].([]any)
	for i, n := range nots {
		if nm, ok := n.(map[string]any); ok {
			out = append(out, s.selectorKinds(nm, fmt.Sprintf("not[%d].", i))...)
		}
	}
	return out
}

func (s *KindSet) selectorKinds(m map[string]any, prefix string) []Problem {
	var out []Problem
	kinds, _ := m["kinds"].([]any)
	for i, k := range kinds {
		name, ok := k.(string)
		if !ok || !selectorKindRE.MatchString(name) {
			continue
		}
		if _, err := s.ResolveKind(name); err != nil {
			out = append(out, Problem{fmt.Sprintf("%skinds[%d]", prefix, i), err.Error() + "; as written it selects nothing"})
		}
	}
	return out
}

// SelectorProblems is what CheckSelector says of each entity selector in
// an entity document, as YAML or JSON decodes it, where its kind's schema
// has one, such as a Workflow's spec.targets[0]; nothing for a document
// whose kind is not loaded, which Decode reports.
func (s *KindSet) SelectorProblems(doc any) []Problem {
	m, _ := normalize(doc).(map[string]any)
	av, _ := m["apiVersion"].(string)
	kind, _ := m["kind"].(string)
	spec, _ := m["spec"].(map[string]any)
	group, name, x, problem := s.kindOf(av, kind)
	if problem != "" || spec == nil {
		return nil
	}
	paths := builtinSelectors[KindRef(group, name)]
	if x != nil {
		paths = x.selectors
	}
	var out []Problem
	for _, p := range paths {
		for _, site := range selectorSites(spec, p) {
			for _, sp := range s.CheckSelector(site.v) {
				out = append(out, Problem{"spec." + site.at + "." + sp.Path, sp.Message})
			}
		}
	}
	return out
}

// selectorSites are the places in spec that a path of selectorPathsOf
// reaches, in order, keys of a mapping sorted. Where the spec does not have
// the shape the path says there is none: the schema says what is wrong.
func selectorSites(spec map[string]any, path string) []refSite {
	var out []refSite
	var walk func(v any, segs []string, at string)
	walk = func(v any, segs []string, at string) {
		if len(segs) == 0 {
			out = append(out, refSite{at: at, v: v})
			return
		}
		seg, each := strings.CutSuffix(segs[0], "[]")
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		keys := []string{seg}
		if seg == "*" {
			keys = slices.Sorted(maps.Keys(m))
		}
		for _, k := range keys {
			x, ok := m[k]
			if !ok || x == nil {
				continue
			}
			here := k
			if at != "" {
				here = at + "." + k
			}
			if !each {
				walk(x, segs[1:], here)
				continue
			}
			l, _ := x.([]any)
			for i, item := range l {
				walk(item, segs[1:], fmt.Sprintf("%s[%d]", here, i))
			}
		}
	}
	walk(spec, strings.Split(path, "."), "")
	return out
}
