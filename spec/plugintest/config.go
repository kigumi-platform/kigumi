package plugintest

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// configRow is a table row, with its first cell when that names an option.
var configRow = regexp.MustCompile("(?m)^\\| `([A-Za-z][A-Za-z0-9_.\\[\\]-]*)`.*$")

// documented reports whether the section documents option o: by name, in
// its parent's row (a row for match naming `kinds` documents match.kinds),
// or, for an object, through rows for its options (a row for
// entityTab.match documents entityTab).
func documented(section string, rows map[string]string, o string) bool {
	if strings.Contains(section, "`"+o+"`") {
		return true
	}
	if i := strings.LastIndex(o, "."); i >= 0 && strings.Contains(rows[o[:i]], "`"+o[i+1:]+"`") {
		return true
	}
	for r := range rows {
		if strings.HasPrefix(r, o+".") {
			return true
		}
	}
	return false
}

// configDocumented compares the README's Configuration section with the
// manifest's configSchema (see Config).
func (s *Suite) configDocumented() []string {
	s.mu.Lock()
	manifest := s.manifest
	s.mu.Unlock()
	if manifest == nil {
		if !openapitest.RunAll() {
			return nil // tests were selected; the manifest's may not be among them
		}
		return []string{"config: no test fetched the manifest"}
	}
	var m struct {
		ConfigSchema map[string]any `json:"configSchema"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return []string{"config: manifest: " + err.Error()}
	}
	var bad []string
	for _, o := range undescribed(m.ConfigSchema, "") {
		bad = append(bad, "config: configSchema option `"+o+"` has no description")
	}
	all := map[string]bool{}
	var listed []string
	options(m.ConfigSchema, "", 0, all, &listed)
	if len(listed) == 0 {
		sort.Strings(bad)
		return bad
	}
	b, err := os.ReadFile(s.readme)
	if err != nil {
		return []string{"config: " + err.Error()}
	}
	section, ok := configSection(string(b))
	if !ok {
		return []string{"config: " + s.readme + " has no \"## Configuration\" section"}
	}
	rows := map[string]string{} // option -> its row
	for _, row := range configRow.FindAllStringSubmatch(section, -1) {
		rows[row[1]] = row[0]
		if !all[row[1]] {
			bad = append(bad, "config: "+s.readme+" documents `"+row[1]+"`, which the configSchema does not have")
		}
	}
	for _, o := range listed {
		if !documented(section, rows, o) {
			bad = append(bad, "config: "+s.readme+" does not document `"+o+"`")
		}
	}
	sort.Strings(bad)
	return bad
}

// options collects the schema's options: every one in all, with array items
// as name[], and those to two levels, outside arrays, in listed.
func options(schema map[string]any, prefix string, depth int, all map[string]bool, listed *[]string) {
	props, _ := schema["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := prefix + n
		all[p] = true
		if depth < 2 && !strings.Contains(p, "[]") {
			*listed = append(*listed, p)
		}
		sub, _ := props[n].(map[string]any)
		options(sub, p+".", depth+1, all, listed)
		if items, ok := sub["items"].(map[string]any); ok {
			options(items, p+"[].", depth+1, all, listed)
		}
	}
}

// undescribed lists the schema's options, at any depth, that have no
// description: the schema is where editors and tools explain an option.
// Array items are name[], map values name.*.
func undescribed(schema map[string]any, prefix string) []string {
	var out []string
	props, _ := schema["properties"].(map[string]any)
	for n, v := range props {
		sub, _ := v.(map[string]any)
		if d, _ := sub["description"].(string); d == "" {
			if _, ref := sub["$ref"]; !ref {
				out = append(out, prefix+n)
			}
		}
		out = append(out, undescribed(sub, prefix+n+".")...)
	}
	trim := strings.TrimSuffix(prefix, ".")
	if items, ok := schema["items"].(map[string]any); ok {
		out = append(out, undescribed(items, trim+"[].")...)
	}
	if values, ok := schema["additionalProperties"].(map[string]any); ok {
		out = append(out, undescribed(values, prefix+"*.")...)
	}
	for _, k := range []string{"anyOf", "oneOf", "allOf"} {
		alts, _ := schema[k].([]any)
		for _, a := range alts {
			if sub, ok := a.(map[string]any); ok {
				out = append(out, undescribed(sub, prefix)...)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// configSection is the README's "## Configuration" section, up to the next
// heading of the same level.
func configSection(readme string) (string, bool) {
	_, after, ok := strings.Cut("\n"+readme, "\n## Configuration\n")
	if !ok {
		return "", false
	}
	if i := strings.Index(after, "\n## "); i >= 0 {
		after = after[:i]
	}
	return after, true
}
