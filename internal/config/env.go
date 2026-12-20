package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// EnvPrefix starts the environment variables that set kigumi.yml's keys:
// KIGUMI__SERVER__BASEURL sets server.baseUrl. Levels are separated by a
// double underscore, so the single-underscore KIGUMI_* variables core gives
// plugins, and the CLI's KIGUMI_SERVER, are never read as config.
const EnvPrefix = "KIGUMI__"

// envFileSuffix on a variable's name reads its value from the file it
// names, as for Docker and Kubernetes secrets, when the name without it is
// a setting and the name with it is not.
const envFileSuffix = "_FILE"

// maxEnvFile bounds a value read from a file: settings are short.
const maxEnvFile = 1 << 20

// envSetting is one KIGUMI__ variable.
type envSetting struct {
	name  string   // the variable, such as KIGUMI__SERVER__BASEURL
	segs  []string // its levels, such as SERVER, BASEURL
	value string
	file  string // the file the value was read from, for a _FILE variable
	// added marks a plugin the variable added, by name: its errors are
	// the variable's, but its other fields are not.
	added bool
}

// FileLess reports whether the config is the environment's KIGUMI__
// variables alone, with no file.
func (c *Config) FileLess() bool { return c.noFile }

// EnvVariables lists the names, never the values, of the KIGUMI__
// variables that set keys, sorted.
func (c *Config) EnvVariables() []string {
	var out []string
	for _, s := range c.env {
		out = append(out, s.name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// HasEnv reports whether environ holds any KIGUMI__ variable, so kigumi
// can run with no config file at all.
func HasEnv(environ []string) bool {
	return slices.ContainsFunc(environ, func(kv string) bool { return strings.HasPrefix(kv, EnvPrefix) })
}

// envSettings lists environ's KIGUMI__ variables, shortest path first, so
// a whole object set by one is refined by deeper ones, then by name.
func envSettings(environ []string) []envSetting {
	var out []envSetting
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, EnvPrefix) {
			continue
		}
		out = append(out, envSetting{name: name, segs: strings.Split(strings.TrimPrefix(name, EnvPrefix), "__"), value: value})
	}
	slices.SortFunc(out, func(a, b envSetting) int {
		if len(a.segs) != len(b.segs) {
			return len(a.segs) - len(b.segs)
		}
		return strings.Compare(a.name, b.name)
	})
	return out
}

// envNorm is a key or segment compared without case, '-', '_' or '.', so
// BASEURL and BASE_URL both name baseUrl, CATALOG_SOURCE_GIT the plugin
// catalog-source-git, and CATALOG_V1 the capability catalog.v1.
func envNorm(s string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "").Replace(s))
}

// New map keys an env segment names, when the map has no matching key yet.
const (
	keyCamel      = "camel"      // PAGE_SIZE -> pageSize (plugins' config, picker params)
	keyKebab      = "kebab"      // MY_PICKER -> my-picker (pickers, plugins)
	keyVerbatim   = "verbatim"   // OTEL_EXPORTER_OTLP_HEADERS as it is (plugins[].env)
	keyCapability = "capability" // CATALOG_SOURCE_V1 -> catalog-source.v1 (delegation)
)

// mapKeyRules are how a new key of each map field is written, by its yaml
// key; any other map's keys are camelCase.
var mapKeyRules = map[string]string{"env": keyVerbatim, "pickers": keyKebab, "delegation": keyCapability}

// capabilitySuffix is a capability's version, as an env name writes it.
var capabilitySuffix = regexp.MustCompile(`-v([0-9]+)$`)

func newKey(seg, rule string) string {
	switch rule {
	case keyVerbatim:
		return seg
	case keyKebab:
		return strings.ReplaceAll(strings.ToLower(seg), "_", "-")
	case keyCapability:
		return capabilitySuffix.ReplaceAllString(strings.ReplaceAll(strings.ToLower(seg), "_", "-"), ".v$1")
	}
	words := strings.Split(strings.ToLower(seg), "_")
	for i := 1; i < len(words); i++ {
		if words[i] != "" {
			words[i] = strings.ToUpper(words[i][:1]) + words[i][1:]
		}
	}
	return strings.Join(words, "")
}

// envBinder writes KIGUMI__ variables into the config's YAML tree, so the
// same key checks, decoding and validation then apply as to the file.
type envBinder struct {
	readFile func(string) ([]byte, error)
	// paths are the YAML paths env set, such as plugins[2].config.pageSize,
	// by the variable that set each.
	paths map[string]envSetting
	// mine are the nodes env wrote: ${NAME} in them is not expanded.
	mine map[*yaml.Node]bool
	// sections are the variables under each section of the config, as
	// sectionHashes names them, so a change shows as that section's.
	sections map[string][]string
}

var errNotSetting = errors.New("not a setting")

// apply writes each variable of environ into root and answers the errors,
// naming the variables.
func (b *envBinder) apply(root *yaml.Node, environ []string) Errors {
	var errs Errors
	set := map[string]string{} // path -> the variable that set it
	for _, s := range envSettings(environ) {
		if slices.Contains(s.segs, "") {
			errs = append(errs, FieldError{Env: s.name, Msg: "levels are separated by exactly two underscores"})
			continue
		}
		path, err := b.set(root, reflect.TypeFor[Config](), s, s.segs, "", "")
		if errors.Is(err, errNotSetting) && strings.HasSuffix(s.name, envFileSuffix) {
			// KIGUMI__X__Y_FILE: the value of x.y, from a file.
			f := s
			f.segs = slices.Clone(s.segs)
			f.segs[len(f.segs)-1] = strings.TrimSuffix(f.segs[len(f.segs)-1], envFileSuffix)
			f.file = s.value
			first := err
			if f.value, err = b.read(s.value); err == nil {
				path, err = b.set(root, reflect.TypeFor[Config](), f, f.segs, "", "")
			}
			if errors.Is(err, errNotSetting) {
				err = first // neither the name nor the name without _FILE is a setting
			}
		}
		if err != nil {
			errs = append(errs, FieldError{Env: s.name, Msg: strings.TrimPrefix(err.Error(), errNotSetting.Error()+": ")})
			continue
		}
		if other, ok := set[path]; ok {
			errs = append(errs, FieldError{Env: s.name, Path: path, Msg: "also set by " + other})
		}
		set[path] = s.name
	}
	return errs
}

// read reads a _FILE variable's file, without the one line ending a file
// usually has.
func (b *envBinder) read(path string) (string, error) {
	if path == "" {
		return "", errors.New("names no file")
	}
	data, err := b.readFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, errors.Unwrap(err))
	}
	if len(data) > maxEnvFile {
		return "", fmt.Errorf("%s is over %d bytes", path, maxEnvFile)
	}
	s := strings.TrimSuffix(string(data), "\n")
	return strings.TrimSuffix(s, "\r"), nil
}

// set writes s's value at segs below n, a node of type t at path, and
// answers the path it set. rule names new keys of a map n.
func (b *envBinder) set(n *yaml.Node, t reflect.Type, s envSetting, segs []string, path, rule string) (string, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if len(segs) == 0 {
		if err := b.assign(n, t, s.value); err != nil {
			if s.file != "" {
				// The file's value may be a secret: never in an error.
				return "", fmt.Errorf("%s: the value in %s does not fit: %s", path, s.file, strings.SplitN(err.Error(), ",", 2)[0])
			}
			return "", fmt.Errorf("%s: %w", path, err)
		}
		b.paths[path] = s
		b.markSection(path, s.name)
		return path, nil
	}
	seg := segs[0]
	switch {
	case t.Kind() == reflect.Struct:
		for f := range t.Fields() {
			key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if key == "" || key == "-" || envNorm(key) != envNorm(seg) {
				continue
			}
			return b.set(b.child(n, key), f.Type, s, segs[1:], join(path, key), mapKeyRules[key])
		}
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		key, ok := b.mapKey(n, seg, rule)
		if !ok && len(segs) == 1 && strings.HasSuffix(seg, envFileSuffix) {
			return "", fmt.Errorf("%w: %s", errNotSetting, seg)
		}
		return b.set(b.child(n, key), t.Elem(), s, segs[1:], join(path, key), keyCamel)
	case t.Kind() == reflect.Interface:
		// A free-form object, such as a plugin's config.
		if n.Kind != 0 && n.Kind != yaml.MappingNode && !isNull(n) {
			return "", fmt.Errorf("%s is not an object", path)
		}
		key, ok := b.mapKey(n, seg, keyCamel)
		if !ok && len(segs) == 1 && strings.HasSuffix(seg, envFileSuffix) {
			// A new key ending in _FILE is a value read from a file.
			return "", fmt.Errorf("%w: %s", errNotSetting, seg)
		}
		return b.set(b.child(n, key), t, s, segs[1:], join(path, key), keyCamel)
	case t.Kind() == reflect.Slice && t != reflect.TypeFor[[]PluginRef]():
		return "", fmt.Errorf("%s is a list: set it whole, as JSON", path)
	case t == reflect.TypeFor[[]PluginRef]():
		// Plugins are named, not numbered: a list's order is no address.
		i := b.plugin(n, seg, s.name)
		return b.set(n.Content[i], t.Elem(), s, segs[1:], fmt.Sprintf("plugins[%d]", i), "")
	}
	if path == "" {
		return "", fmt.Errorf("%w: no setting %s", errNotSetting, seg)
	}
	return "", fmt.Errorf("%w: %s has no setting %s", errNotSetting, path, seg)
}

// child answers the value of key in n, a mapping (made one if it is still
// empty), added when missing.
func (b *envBinder) child(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		*n = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		b.mine[n] = true
	}
	if v := mapValue(n, key); v != nil {
		return v
	}
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	v := &yaml.Node{}
	b.mine[k], b.mine[v] = true, true
	n.Content = append(n.Content, k, v)
	return v
}

// mapKey is the key of n that seg names: one already there, compared as
// envNorm does (ok), else a new one written by rule.
func (b *envBinder) mapKey(n *yaml.Node, seg, rule string) (key string, ok bool) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i].Value; envNorm(k) == envNorm(seg) {
				return k, true
			}
		}
	}
	return newKey(seg, rule), false
}

// plugin answers the index in n, the plugins list (made one if empty), of
// the plugin seg names, adding {name: <seg as kebab-case>} when none does.
func (b *envBinder) plugin(n *yaml.Node, seg, env string) int {
	if n.Kind != yaml.SequenceNode {
		*n = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		b.mine[n] = true
	}
	for i, item := range n.Content {
		if v := mapValue(item, "name"); v != nil && envNorm(v.Value) == envNorm(seg) {
			return i
		}
	}
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	b.mine[item] = true
	n.Content = append(n.Content, item)
	name := b.child(item, "name")
	*name = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: newKey(seg, keyKebab)}
	b.paths[fmt.Sprintf("plugins[%d]", len(n.Content)-1)] = envSetting{name: env, added: true}
	b.paths[fmt.Sprintf("plugins[%d].name", len(n.Content)-1)] = envSetting{name: env}
	return len(n.Content) - 1
}

// assign makes n the value v, read as t: strings as they are, booleans and
// numbers checked, lists and objects as JSON (or YAML), free-form values
// as YAML.
func (b *envBinder) assign(n *yaml.Node, t reflect.Type, v string) error {
	scalar := func(tag, value string) {
		*n = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
		b.mine[n] = true
	}
	switch t.Kind() {
	case reflect.String:
		scalar("!!str", v)
	case reflect.Bool:
		switch strings.ToLower(v) {
		case "true", "false":
			scalar("!!bool", strings.ToLower(v))
		default:
			return fmt.Errorf("must be true or false, got %q", v)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if _, err := strconv.ParseInt(v, 10, t.Bits()); err != nil {
			return fmt.Errorf("must be a whole number, got %q", v)
		}
		scalar("!!int", v)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if _, err := strconv.ParseUint(v, 10, t.Bits()); err != nil {
			return fmt.Errorf("must be a whole number of 0 or more, got %q", v)
		}
		scalar("!!int", v)
	case reflect.Float32, reflect.Float64:
		if _, err := strconv.ParseFloat(v, t.Bits()); err != nil {
			return fmt.Errorf("must be a number, got %q", v)
		}
		scalar("!!float", v)
	case reflect.Interface:
		// A free-form value: JSON or a YAML scalar, as a plugin's config
		// would read it in the file, else the text as it is.
		var doc yaml.Node
		if yaml.Unmarshal([]byte(v), &doc) != nil || len(doc.Content) == 0 ||
			(doc.Content[0].Kind != yaml.ScalarNode && !strings.HasPrefix(strings.TrimSpace(v), "[") && !strings.HasPrefix(strings.TrimSpace(v), "{")) {
			scalar("!!str", v)
			return nil
		}
		*n = *doc.Content[0]
		b.own(n)
	default:
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(v), &doc); err != nil {
			return fmt.Errorf("must be JSON: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		}
		val := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: ""}
		if len(doc.Content) > 0 {
			val = doc.Content[0]
		}
		switch k := t.Kind(); {
		case k == reflect.Slice && val.Kind != yaml.SequenceNode:
			return fmt.Errorf("must be a JSON list, such as [\"a\", \"b\"]")
		case (k == reflect.Map || k == reflect.Struct) && val.Kind != yaml.MappingNode:
			return fmt.Errorf("must be a JSON object, such as {\"key\": \"value\"}")
		}
		*n = *val
		b.own(n)
	}
	return nil
}

// own marks n and everything under it as env's, with no line in the file.
func (b *envBinder) own(n *yaml.Node) {
	b.mine[n] = true
	n.Line, n.Column = 0, 0
	for _, c := range n.Content {
		b.own(c)
	}
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// markSection notes that env set something in path's section, as
// sectionHashes names sections: the top-level key, or plugins.<name>.
func (b *envBinder) markSection(path, env string) {
	sec, _, _ := strings.Cut(path, ".")
	sec, _, _ = strings.Cut(sec, "[")
	b.sections[sec] = append(b.sections[sec], path+"\x00"+env)
}

// envHash folds the variables that set each section into its hash, by
// name and path but never value, as a file's ${NAME} is hashed unexpanded:
// a secret's hash is never written down. plugin names the plugins of the
// tree, by index, for plugins.<name>.
func envHash(sections map[string]string, set map[string][]string, plugin func(path string) string) {
	bySection := map[string][]string{}
	for sec, entries := range set {
		for _, e := range entries {
			path, _, _ := strings.Cut(e, "\x00")
			key := sec
			if sec == "plugins" {
				key = "plugins." + plugin(path)
			}
			bySection[key] = append(bySection[key], e)
		}
	}
	for key, entries := range bySection {
		slices.Sort(entries)
		h := sha256.New()
		io.WriteString(h, sections[key])
		for _, e := range entries {
			io.WriteString(h, "\n"+e)
		}
		sections[key] = fmt.Sprintf("%x", h.Sum(nil))
	}
}

// osReadFile is os.ReadFile, for a _FILE variable's file.
var osReadFile = os.ReadFile
