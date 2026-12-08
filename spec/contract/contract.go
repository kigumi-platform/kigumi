// Package contract decides which of kigumi's documents covers an exchange
// with a plugin, and checks the plugin's answer against it. Plugin tests
// (plugintest) and core (server.contractCheck) use it alike, so both hold a
// plugin to the same rules:
//
//   - /_kigumi/cap/<capability>/... is checked against the capability's
//     contract, when spec has one and the plugin provides it; a plugin must
//     not answer for one it does not provide;
//   - any other /_kigumi/... against the plugin protocol;
//   - /api<mount>/... against the plugin's own API document, and without one
//     every answer there but 404 and 405 is a violation;
//   - anything else (pages, static files) is not checked.
//
// Under a document, an answer to an undocumented operation is a violation
// unless it is 404 or 405.
package contract

import (
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// Checker holds the plugin protocol and the capability contracts.
type Checker struct {
	protocol  *openapitest.Doc
	contracts map[string]*openapitest.Doc
}

// New loads the documents from spec.
func New() *Checker {
	c := &Checker{protocol: load("plugin/openapi.yml"), contracts: map[string]*openapitest.Doc{}}
	names, err := fs.Glob(spec.FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	for _, n := range names {
		c.contracts[strings.Split(n, "/")[1]] = load(n)
	}
	return c
}

func load(name string) *openapitest.Doc {
	b, err := spec.FS.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return openapitest.MustParse(b)
}

// Protocol is the plugin protocol document.
func (c *Checker) Protocol() *openapitest.Doc { return c.protocol }

// Contract is the contract of a capability, or nil when spec has none.
func (c *Checker) Contract(capability string) *openapitest.Doc { return c.contracts[capability] }

// API is a plugin's own API: its mount, its document (nil when it declares
// none) and the relative paths it serves but leaves out of the document,
// such as the document itself.
type API struct {
	Mount string
	Doc   *openapitest.Doc
	Skip  []string
}

// Exchange is one request to a plugin and the plugin's answer. Body is
// needed only when NeedsBody says so.
type Exchange struct {
	Method      string
	Path        string   // as the plugin receives it
	API         *API     // nil: the plugin has no mount
	Provides    []string // the capabilities the plugin provides
	Status      int
	ContentType string
	Body        []byte
	// Open lets through object fields the document does not name: live
	// answers, where a plugin may be newer than core's documents, set it;
	// tests do not, so a field is documented before it ships.
	Open bool
}

// Check reports which document covers the exchange ("" when none does, and
// it is not checked) and what is wrong with the answer, nil when nothing is.
func (c *Checker) Check(x Exchange) (document string, err error) {
	name, doc, rel, skip := c.route(x.Path, x.API)
	switch {
	case name == "" || skip:
		return name, nil
	case doc == nil:
		if quiet(x.Status) {
			return name, nil
		}
		return name, fmt.Errorf("%s %s answered %d but %s has no document", x.Method, x.Path, x.Status, name)
	case c.contracts[name] == doc && !slices.Contains(x.Provides, name):
		if quiet(x.Status) {
			return name, nil
		}
		return name, fmt.Errorf("%s %s answered %d but the plugin does not provide %s", x.Method, x.Path, x.Status, name)
	}
	if _, ok := doc.Find(x.Method, rel); !ok {
		if quiet(x.Status) {
			return name, nil
		}
		return name, fmt.Errorf("%s %s answered %d but is not documented", x.Method, rel, x.Status)
	}
	if x.Open {
		return name, doc.CheckResponseOpen(x.Method, rel, x.Status, x.ContentType, x.Body)
	}
	return name, doc.CheckResponse(x.Method, rel, x.Status, x.ContentType, x.Body)
}

// Op is the operation of a provided capability's contract that serves
// method on path (under /_kigumi/cap/), and its capability; false for any
// other path.
func (c *Checker) Op(method, path string) (capability string, op openapitest.Op, ok bool) {
	rest, ok := strings.CutPrefix(path, "/_kigumi/cap/")
	if !ok {
		return "", openapitest.Op{}, false
	}
	capability, _, _ = strings.Cut(rest, "/")
	d := c.contracts[capability]
	if d == nil {
		return "", openapitest.Op{}, false
	}
	op, ok = d.Find(method, path)
	return capability, op, ok
}

// quiet statuses are what any server answers for a path or method it does
// not serve.
func quiet(status int) bool {
	return status == http.StatusNotFound || status == http.StatusMethodNotAllowed
}

// route names the document for path, the document (nil for an API without
// one) and the path relative to it.
func (c *Checker) route(path string, api *API) (name string, doc *openapitest.Doc, rel string, skip bool) {
	if rest, ok := strings.CutPrefix(path, "/_kigumi/cap/"); ok {
		capability, _, _ := strings.Cut(rest, "/")
		if d := c.contracts[capability]; d != nil {
			return capability, d, path, false
		}
		return "", nil, "", false // a capability spec does not define
	}
	if strings.HasPrefix(path, "/_kigumi/") {
		return "plugin protocol", c.protocol, path, false
	}
	if api != nil && api.Mount != "" {
		prefix := "/api" + strings.TrimRight(api.Mount, "/")
		if rel, ok := strings.CutPrefix(path, prefix); ok && strings.HasPrefix(rel, "/") {
			for _, s := range api.Skip {
				if rel == s {
					return "API " + api.Mount, api.Doc, rel, true
				}
			}
			return "API " + api.Mount, api.Doc, rel, false
		}
	}
	return "", nil, "", false
}

// NeedsBody reports whether Check reads the body of an answer with this
// content type: only JSON bodies are checked against schemas.
func NeedsBody(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json"))
}
