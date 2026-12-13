// Package openapitest checks HTTP responses against an OpenAPI 3.1 document,
// so tests catch a handler and its documentation drifting apart: an
// undocumented path, method, status or content type, or a JSON body that does
// not match its schema.
package openapitest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"
)

// docURL names the document for the schema library. An absolute URN, so the
// library never resolves it against the working directory.
const docURL = "urn:kigumi:openapi"

// Doc is a parsed OpenAPI document.
type Doc struct {
	doc map[string]any
	ops []Op

	mu      sync.Mutex
	c       *jsonschema.Compiler
	schemas map[string]*jsonschema.Schema
	hit     map[string]bool // operations CheckResponse has seen
}

// Op is one documented operation.
type Op struct {
	Method string // upper case
	Path   string // as documented, with {templates}
	// Optional is x-kigumi-optional: true on the operation: only some providers of
	// the contract implement it, so Untested does not ask for a test of it.
	Optional bool
	// Requires is x-kigumi-requires: the contract permissions a provider
	// checks, any of them, for the caller before it answers 2xx; nil when
	// the operation has none. RequiresEach says it checks them for each item
	// it answers, so an answer without items needs no check.
	Requires     []string
	RequiresEach bool
	re           *regexp.Regexp
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Parse reads a YAML or JSON OpenAPI document.
func Parse(data []byte) (*Doc, error) {
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	// Through JSON so numbers and keys are what the schema library expects.
	js, err := json.Marshal(normalize(raw))
	if err != nil {
		return nil, err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return nil, err
	}
	doc, ok := inst.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not an object")
	}
	if old := unprefixed(doc); len(old) > 0 {
		return nil, fmt.Errorf("the document uses kigumi's extensions by their old names: %s", strings.Join(old, ", "))
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource(docURL, doc); err != nil {
		return nil, err
	}
	d := &Doc{doc: doc, c: c, schemas: map[string]*jsonschema.Schema{}, hit: map[string]bool{}}
	paths, _ := doc["paths"].(map[string]any)
	for p, item := range paths {
		item, _ := item.(map[string]any)
		for _, m := range methods {
			if op, ok := item[m]; ok {
				op, _ := op.(map[string]any)
				o := Op{Method: strings.ToUpper(m), Path: p, Optional: op["x-kigumi-optional"] == true, re: template(p)}
				if req, ok := op["x-kigumi-requires"].(map[string]any); ok {
					list, _ := req["anyOf"].([]any)
					for _, v := range list {
						if s, ok := v.(string); ok {
							o.Requires = append(o.Requires, s)
						}
					}
					o.RequiresEach = req["each"] == "item"
				}
				d.ops = append(d.ops, o)
			}
		}
	}
	sort.Slice(d.ops, func(i, j int) bool {
		if d.ops[i].Path != d.ops[j].Path {
			return d.ops[i].Path < d.ops[j].Path
		}
		return d.ops[i].Method < d.ops[j].Method
	})
	return d, nil
}

// MustParse is Parse for documents embedded in the binary.
func MustParse(data []byte) *Doc {
	d, err := Parse(data)
	if err != nil {
		panic(err)
	}
	return d
}

// Ops lists the documented operations, sorted by path then method.
func (d *Doc) Ops() []Op { return d.ops }

// Find returns the operation that serves method and path. HEAD falls back to
// GET, as Go's servers answer it.
func (d *Doc) Find(method, path string) (Op, bool) {
	for _, m := range []string{method, http.MethodGet} {
		for _, op := range d.ops {
			if op.Method == m && op.re.MatchString(path) {
				return op, true
			}
		}
		if method != http.MethodHead {
			break
		}
	}
	return Op{}, false
}

// Covers reports whether some operation's path matches path, whatever the
// method.
func (d *Doc) Covers(path string) bool {
	for _, op := range d.ops {
		if op.re.MatchString(path) {
			return true
		}
	}
	return false
}

// CheckResponse returns an error unless the response is documented: the
// operation, its status (exact, NXX or default), its content type and, for
// JSON, its body against the schema, every object field in it named by the
// schema. It marks the operation tested.
func (d *Doc) CheckResponse(method, path string, status int, contentType string, body []byte) error {
	return d.check(method, path, status, contentType, body, false)
}

// CheckResponseOpen is CheckResponse letting through object fields the
// schema does not name, as a live answer from a plugin newer than the
// document may have.
func (d *Doc) CheckResponseOpen(method, path string, status int, contentType string, body []byte) error {
	return d.check(method, path, status, contentType, body, true)
}

func (d *Doc) check(method, path string, status int, contentType string, body []byte, open bool) error {
	op, ok := d.Find(method, path)
	if !ok {
		return fmt.Errorf("%s %s: no documented operation", method, path)
	}
	d.mu.Lock()
	d.hit[op.Method+" "+op.Path] = true
	d.mu.Unlock()
	ptr := "/paths/" + escape(op.Path) + "/" + strings.ToLower(op.Method) + "/responses"
	responses, _ := d.at(ptr).(map[string]any)
	code := strconv.Itoa(status)
	key := ""
	for _, k := range []string{code, code[:1] + "XX", code[:1] + "xx", "default"} {
		if _, ok := responses[k]; ok {
			key = k
			break
		}
	}
	if key == "" {
		return fmt.Errorf("%s %s (%s %s): status %d not documented", method, path, op.Method, op.Path, status)
	}
	ptr += "/" + escape(key)
	resp, ptr := d.deref(ptr)
	content, _ := resp["content"].(map[string]any)
	if len(content) == 0 || method == http.MethodHead || status == http.StatusNotModified {
		return nil
	}
	if _, any := content["*/*"]; any && contentType == "" {
		return nil
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("%s %s: status %d: content type %q: %v", method, path, status, contentType, err)
	}
	media := ""
	for _, k := range []string{mt, strings.SplitN(mt, "/", 2)[0] + "/*", "*/*"} {
		if _, ok := content[k]; ok {
			media = k
			break
		}
	}
	if media == "" {
		return fmt.Errorf("%s %s: status %d: content type %s not documented", method, path, status, mt)
	}
	if mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return nil
	}
	ptr += "/content/" + escape(media) + "/schema"
	if d.at(ptr) == nil {
		return nil
	}
	sch, err := d.schema(ptr)
	if err != nil {
		return fmt.Errorf("%s %s: schema %s: %v", method, path, ptr, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s: status %d: body is not JSON: %v", method, path, status, err)
	}
	if err := sch.Validate(inst); err != nil {
		return fmt.Errorf("%s %s: status %d: body does not match %s: %s", method, path, status, ptr, mismatch(err))
	}
	// A field the document does not name is one clients cannot know is
	// there to stay: document it, or stop sending it.
	if open {
		return nil
	}
	var extra []string
	d.undocumented(d.at(ptr), inst, "", &extra, 0)
	if len(extra) > 0 {
		return fmt.Errorf("%s %s: status %d: body has fields %s does not document: %s", method, path, status, ptr, strings.Join(extra, ", "))
	}
	return nil
}

// undocumented adds to out the place of every object property in v, a
// JSON body, that the schema node does not name. An object schema that
// names no properties, or allows others (additionalProperties,
// patternProperties), is free-form: its keys are not checked, though
// values of an additionalProperties schema are. Under allOf, anyOf and
// oneOf a property any branch names is documented; its value is checked
// further only when exactly one schema describes it.
func (d *Doc) undocumented(node any, v any, at string, out *[]string, depth int) {
	n := d.resolve(node)
	if n == nil || depth > 32 {
		return
	}
	branches := []map[string]any{n}
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		alts, _ := n[k].([]any)
		for _, a := range alts {
			if b := d.resolve(a); b != nil {
				branches = append(branches, b)
			}
		}
	}
	switch v := v.(type) {
	case map[string]any:
		props := map[string][]any{}
		named, open := false, false
		var values any
		for _, b := range branches {
			if p, ok := b["properties"].(map[string]any); ok {
				named = true
				for k, s := range p {
					props[k] = append(props[k], s)
				}
			}
			if _, ok := b["patternProperties"]; ok {
				open = true
			}
			switch ap := b["additionalProperties"].(type) {
			case bool:
				open = open || ap
			case map[string]any:
				open, values = true, ap
			}
		}
		for _, k := range sortedKeys(v) {
			s, ok := props[k]
			switch {
			case ok && len(s) == 1:
				d.undocumented(s[0], v[k], at+"/"+escape(k), out, depth+1)
			case ok:
			case values != nil:
				d.undocumented(values, v[k], at+"/"+escape(k), out, depth+1)
			case named && !open:
				*out = append(*out, "'"+at+"/"+escape(k)+"'")
			}
		}
	case []any:
		var items []any
		for _, b := range branches {
			if it, ok := b["items"]; ok {
				items = append(items, it)
			}
		}
		if len(items) != 1 {
			return
		}
		for i, e := range v {
			d.undocumented(items[0], e, at+"/"+strconv.Itoa(i), out, depth+1)
		}
	}
}

// resolve follows a schema node's local $refs.
func (d *Doc) resolve(node any) map[string]any {
	for range 8 {
		n, _ := node.(map[string]any)
		ref, ok := n["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#") {
			return n
		}
		node = d.at(strings.TrimPrefix(ref, "#"))
	}
	return nil
}

var printer = message.NewPrinter(language.English)

// mismatch says what is wrong with a body, one item per failed keyword, each
// at its place in the body: "at '/items/0': missing property 'name'". The
// caller names the schema by its pointer in the document, so the library's
// schema URLs are left out.
func mismatch(err error) string {
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return err.Error()
	}
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			out = append(out, fmt.Sprintf("at '%s': %s", pointer(e.InstanceLocation), e.ErrorKind.LocalizedString(printer)))
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return strings.Join(out, "; ")
}

// pointer is a JSON pointer to a place in the body; "" is the whole body.
func pointer(tokens []string) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteString("/" + escape(t))
	}
	return b.String()
}

// CompileAll compiles every response schema, so a broken schema or $ref
// fails even where no test reaches it.
func (d *Doc) CompileAll() error {
	for _, op := range d.ops {
		ptr := "/paths/" + escape(op.Path) + "/" + strings.ToLower(op.Method) + "/responses"
		responses, _ := d.at(ptr).(map[string]any)
		for code := range responses {
			resp, rptr := d.deref(ptr + "/" + escape(code))
			if resp == nil {
				return fmt.Errorf("%s %s: response %s: unresolved $ref", op.Method, op.Path, code)
			}
			content, _ := resp["content"].(map[string]any)
			for media := range content {
				sptr := rptr + "/content/" + escape(media) + "/schema"
				if d.at(sptr) == nil {
					continue
				}
				if _, err := d.schema(sptr); err != nil {
					return fmt.Errorf("%s %s: response %s %s: %v", op.Method, op.Path, code, media, err)
				}
			}
		}
	}
	return nil
}

// deref follows a response object's $ref to components.
func (d *Doc) deref(ptr string) (map[string]any, string) {
	for range 8 {
		obj, _ := d.at(ptr).(map[string]any)
		ref, ok := obj["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#") {
			return obj, ptr
		}
		ptr = strings.TrimPrefix(ref, "#")
	}
	return nil, ptr
}

func (d *Doc) schema(ptr string) (*jsonschema.Schema, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s, ok := d.schemas[ptr]; ok {
		return s, nil
	}
	s, err := d.c.Compile(docURL + "#" + fragment(ptr))
	if err != nil {
		return nil, err
	}
	d.schemas[ptr] = s
	return s, nil
}

// at returns the value at a JSON pointer, or nil.
func (d *Doc) at(ptr string) any {
	var v any = d.doc
	for tok := range strings.SplitSeq(strings.TrimPrefix(ptr, "/"), "/") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
	}
	return v
}

func escape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// fragment percent-encodes what a URI fragment cannot hold as is.
func fragment(ptr string) string {
	var b strings.Builder
	for _, c := range []byte(ptr) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`"%<>\^`+"`"+`{|}`, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var param = regexp.MustCompile(`\{[^/}]+\}`)

func template(p string) *regexp.Regexp {
	parts := param.Split(p, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + strings.Join(parts, "[^/]+") + "$")
}

// normalize turns YAML's non-string map keys (status codes) into strings.
func normalize(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			v[k] = normalize(x)
		}
		return v
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[fmt.Sprint(k)] = normalize(x)
		}
		return out
	case []any:
		for i, x := range v {
			v[i] = normalize(x)
		}
		return v
	}
	return v
}

// unprefixed names the extensions v uses, at any depth, by the names they
// had before they took the x-kigumi- prefix: a document that still does
// is refused, not read as if it had none.
func unprefixed(v any) []string {
	found := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, c := range v {
				if k == "x-optional" || k == "x-not-error" {
					found[k+" is now x-kigumi-"+strings.TrimPrefix(k, "x-")] = true
				}
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(v)
	return slices.Sorted(maps.Keys(found))
}
