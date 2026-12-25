package catalog

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// FieldTable answers a Markdown table of the fields of one part of the
// contract, in the order the schema lists them: a kind's spec, by the
// kind's name (Component), "entity" for the fields every entity has, a
// mapping entity.yml names, such as "metadata", "annotations", "link" or
// "profile", or the items of a kind's list field, by its path, such as
// "Schedule.intervals" or "Schedule.intervals.times", or "selector" for the
// entity selector and "selector.relations" for its relation items. Docs that show the
// fields are made from it, so they say what the schemas say.
//
// A row has the first paragraph of the field's description; FieldDetails
// has the rest.
func FieldTable(name string) (string, error) {
	var b strings.Builder
	b.WriteString("| Field | Type | Description |\n|---|---|---|\n")
	err := eachField(name, func(r *renderer, field string, s *yaml.Node, req bool) {
		desc := r.summary(s)
		if req {
			desc = strings.TrimSpace(desc + " Required.")
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", field, cell(r.typeOf(s)), cell(desc))
	})
	if err != nil {
		return "", err
	}
	return b.String(), nil
}

// FieldDetails answers, as Markdown, what the descriptions of the fields of
// FieldTable's name hold after their first paragraph, each under its field's
// name; "" when they hold no more.
func FieldDetails(name string) (string, error) {
	var b strings.Builder
	err := eachField(name, func(r *renderer, field string, s *yaml.Node, _ bool) {
		if _, more, ok := strings.Cut(r.text(s), "\n"); ok {
			fmt.Fprintf(&b, "\n**`%s`**\n\n%s\n", field, Prose(more))
		}
	})
	return b.String(), err
}

// Prose is a description as Markdown. In the schemas a paragraph or a list
// item is one line.
func Prose(description string) string {
	var b strings.Builder
	list := false
	for line := range strings.SplitSeq(strings.TrimSpace(description), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		item := strings.HasPrefix(line, "- ")
		if b.Len() > 0 {
			b.WriteString("\n")
			if !item || !list {
				b.WriteString("\n")
			}
		}
		b.WriteString(line)
		list = item
	}
	return b.String()
}

// eachField calls do with each field of a part of the contract, by
// FieldTable's names.
func eachField(name string, do func(r *renderer, field string, s *yaml.Node, required bool)) error {
	entity, err := load("entity.yml")
	if err != nil {
		return err
	}
	var (
		props, patterns *yaml.Node
		required        []string
		file            = entity
	)
	if name == "entity" {
		props = get(entity, "properties")
		_ = get(entity, "required").Decode(&required)
	} else if def := get(get(entity, "$defs"), name); def != nil {
		if items := get(def, "items"); items != nil {
			def = items // a list of mappings: what each item holds
		}
		props, patterns = get(def, "properties"), get(def, "patternProperties")
		if r := get(def, "required"); r != nil {
			_ = r.Decode(&required)
		}
	} else {
		kind, path, _ := strings.Cut(name, ".")
		fileName := "kinds/" + strings.ToLower(kind) + ".yml"
		if kind == "selector" {
			fileName = "selector.yml"
		}
		file, err = load(fileName)
		if err != nil {
			return fmt.Errorf("no kind %q: %w", kind, err)
		}
		obj := file
		if path != "" {
			// Each part is a field, the items of a list field, or the kind's
			// own def of that name, such as Workflow.globs.
			for _, f := range strings.Split(path, ".") {
				next := get(get(obj, "properties"), f)
				if next == nil && obj == file {
					next = get(get(file, "$defs"), f)
				}
				if items := get(next, "items"); items != nil {
					next = items
				}
				if ref := str(get(next, "$ref")); strings.HasPrefix(ref, "#/$defs/") {
					next = get(get(file, "$defs"), strings.TrimPrefix(ref, "#/$defs/"))
				}
				if get(next, "properties") == nil {
					return fmt.Errorf("%s: no field %s with fields", name, f)
				}
				obj = next
			}
		}
		props = get(obj, "properties")
		if r := get(obj, "required"); r != nil {
			_ = r.Decode(&required)
		}
	}
	if props == nil {
		return fmt.Errorf("%s has no fields", name)
	}
	r := &renderer{entity: entity, file: file}
	for i := 0; i+1 < len(props.Content); i += 2 {
		field := props.Content[i].Value
		do(r, field, props.Content[i+1], slices.Contains(required, field))
	}
	if patterns != nil {
		for i := 0; i+1 < len(patterns.Content); i += 2 {
			do(r, keyOf(patterns.Content[i].Value), patterns.Content[i+1], false)
		}
	}
	return nil
}

type renderer struct{ entity, file *yaml.Node }

// typeOf says what a field holds, in words: text, ref (group or user),
// list of refs (component, or any kind), mapping of text and so on. Of the
// kinds a ref field names, the first is the kind of a ref without one.
func (r *renderer) typeOf(s *yaml.Node) string {
	if t := str(get(s, "x-kigumi-doc-type")); t != "" {
		return t // a type the schema's keywords cannot tell, such as a list of globs
	}
	if str(get(s, "$ref")) == "#" {
		return "selector" // the schema itself, as `not` holds selectors
	}
	if ref := str(get(s, "$ref")); ref != "" {
		if strings.HasSuffix(ref, "selector.yml") {
			return "selector"
		}
		def := ref[strings.LastIndex(ref, "/")+1:]
		kinds := ""
		if k := str(get(s, "x-kigumi-default-kind")); k != "" {
			var allowed []string
			if a := get(s, "x-kigumi-allowed-kinds"); a != nil {
				_ = a.Decode(&allowed)
			}
			list := []string{k}
			for _, a := range allowed {
				if a != k {
					list = append(list, a)
				}
			}
			for i := range list {
				list[i] = "`" + list[i] + "`"
			}
			if allowed == nil {
				list = append(list, "any kind")
			}
			kinds = " (" + KindList(list) + ")"
		}
		switch def {
		case "ref":
			return "ref" + kinds
		case "refs":
			return "list of refs" + kinds
		case "name":
			return "name"
		case "annotations":
			return "mapping of text"
		case "metadata":
			return "mapping"
		}
		if d := r.def(ref); d != nil && str(get(d, "type")) != "object" {
			return r.typeOf(d) // a shape of a value, such as a time of day
		}
		return def // a mapping the contract names, such as profile, link or match
	}
	if all := get(s, "allOf"); all != nil && len(all.Content) > 0 {
		return r.typeOf(all.Content[0]) // a shape, narrowed by the rest
	}
	if alts := get(s, "anyOf"); alts != nil {
		var words []string
		for _, a := range alts.Content {
			if w := r.typeOf(a); w != "any" && !slices.Contains(words, w) { // an enum alone says no type
				words = append(words, w)
			}
		}
		return strings.Join(words, " or ")
	}
	if e := get(s, "enum"); e != nil && len(e.Content) <= 5 {
		var vs []string
		for _, v := range e.Content {
			vs = append(vs, "`"+v.Value+"`")
		}
		return "one of " + strings.Join(vs, ", ")
	}
	var types []string
	if t := get(s, "type"); t != nil {
		if t.Kind == yaml.SequenceNode {
			_ = t.Decode(&types)
		} else {
			types = []string{t.Value}
		}
	}
	var words []string
	for _, t := range types {
		switch t {
		case "string":
			if str(get(s, "format")) == "date-time" {
				words = append(words, "time (RFC 3339)")
			} else {
				words = append(words, "text")
			}
		case "object":
			if str(get(get(s, "additionalProperties"), "type")) == "string" {
				words = append(words, "mapping of text")
			} else {
				words = append(words, "mapping")
			}
		case "array":
			words = append(words, "list of "+plural(r.typeOf(get(s, "items"))))
		default:
			words = append(words, t)
		}
	}
	if len(words) == 0 {
		return "any"
	}
	return strings.Join(words, " or ")
}

// text is the field's description, else that of the mapping it refers to.
func (r *renderer) text(s *yaml.Node) string {
	d := str(get(s, "description"))
	if d == "" {
		if def := r.def(str(get(s, "$ref"))); def != nil {
			d = str(get(def, "description"))
		}
	}
	return strings.TrimSpace(d)
}

// summary is the first paragraph of the field's text, with its examples.
func (r *renderer) summary(s *yaml.Node) string {
	d, _, _ := strings.Cut(r.text(s), "\n")
	if ex := get(s, "examples"); ex != nil && len(ex.Content) > 0 {
		var vs []string
		for _, v := range ex.Content {
			if v.Kind == yaml.ScalarNode && !strings.Contains(d, "`"+v.Value+"`") { // a list or mapping does not fit a table cell
				vs = append(vs, "`"+v.Value+"`")
			}
		}
		if len(vs) > 0 {
			d = strings.TrimSpace(d + " Examples: " + strings.Join(vs, ", ") + ".")
		}
	}
	return d
}

// def finds the schema a $ref names in entity.yml or the field's own file.
func (r *renderer) def(ref string) *yaml.Node {
	file, frag, _ := strings.Cut(ref, "#")
	name, ok := strings.CutPrefix(frag, "/$defs/")
	if !ok {
		return nil
	}
	doc := r.file
	if file == "../entity.yml" {
		doc = r.entity
	}
	return get(get(doc, "$defs"), name)
}

// keyOf turns a key pattern into the key people write:
// ^kigumi/synced-at\.[a-z0-9-]+$ is kigumi/synced-at.<plugin>.
func keyOf(pattern string) string {
	k := strings.TrimSuffix(strings.TrimPrefix(pattern, "^"), "$")
	return strings.ReplaceAll(k, `\.[a-z0-9-]+`, ".<plugin>")
}

func plural(s string) string {
	if parts := strings.Split(s, " or "); len(parts) > 1 {
		for i, p := range parts {
			parts[i] = plural(p)
		}
		return strings.Join(parts, " or ")
	}
	switch {
	case s == "text", strings.HasPrefix(s, "mapping of"):
		return s
	case strings.HasPrefix(s, "one of "):
		return "any of " + strings.TrimPrefix(s, "one of ")
	case strings.HasSuffix(s, "ch"):
		return s + "es"
	}
	return s + "s"
}

var spaces = regexp.MustCompile(`\s+`)

// cell makes text one table cell: one line, no column breaks.
func cell(s string) string {
	return strings.ReplaceAll(spaces.ReplaceAllString(strings.TrimSpace(s), " "), "|", `\|`)
}

func load(name string) (*yaml.Node, error) {
	b, err := FS.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return doc.Content[0], nil
}

// get answers the value of key in a mapping, nil when there is none.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func str(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}
