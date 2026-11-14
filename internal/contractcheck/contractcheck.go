// Package contractcheck holds plugins to their contracts at core's boundary
// (server.contractCheck): every answer a plugin gives core, to core's own
// calls and to proxied traffic alike, is checked as spec/contract says. In
// warn mode a violation is logged and counted; in enforce mode the answer is
// also replaced with 502 contract_violation, so a test run fails on it. The
// check sits in the transport of each plugin's client, so it covers plugins in
// any language and cannot be bypassed.
package contractcheck

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/spec/contract"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

const (
	// maxBody is the largest JSON answer checked; larger ones pass unchecked.
	maxBody = 4 << 20
	// maxDoc bounds a plugin's API document.
	maxDoc = 4 << 20
	// docRetry is how long a failed fetch of an API document is remembered.
	docRetry   = time.Minute
	docTimeout = 5 * time.Second
)

// Plugin is what the checks need to know of a registered plugin.
type Plugin struct {
	Mount    string
	Provides []string
	OpenAPI  string // the manifest's api.openapi, "" without one
	Version  string
}

// Checker checks plugins' answers.
type Checker struct {
	enforce    bool
	contracts  *contract.Checker
	lookup     func(name string) (Plugin, bool)
	log        *slog.Logger
	violations *prometheus.CounterVec

	mu   sync.Mutex
	apis map[string]*apiDoc // by plugin name
}

// apiDoc is a plugin's API document. Its own lock keeps a slow fetch from one
// plugin from holding up checks of the others.
type apiDoc struct {
	mu  sync.Mutex
	key string // what it was fetched for: version and path
	doc *openapitest.Doc
	at  time.Time // when a fetch failed
}

// New returns a checker that warns, or with enforce also replaces the answer.
// lookup finds a registered plugin; before registration only the plugin
// protocol applies.
func New(enforce bool, lookup func(name string) (Plugin, bool), log *slog.Logger) *Checker {
	return &Checker{
		enforce:   enforce,
		contracts: contract.New(),
		lookup:    lookup,
		log:       log,
		violations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_contract_violations_total",
			Help: "Plugin answers that break the plugin's contracts (server.contractCheck).",
		}, []string{"plugin", "document"}),
		apis: map[string]*apiDoc{},
	}
}

// Collector is the violations counter, for core's metrics.
func (k *Checker) Collector() prometheus.Collector { return k.violations }

// Wrap returns what plugin.Client.WrapTransport takes for the named plugin.
func (k *Checker) Wrap(name string) func(http.RoundTripper) http.RoundTripper {
	return func(inner http.RoundTripper) http.RoundTripper {
		return &transport{k: k, name: name, inner: inner}
	}
}

type transport struct {
	k     *Checker
	name  string
	inner http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	return t.k.check(t, req, resp), nil
}

func (k *Checker) check(t *transport, req *http.Request, resp *http.Response) *http.Response {
	x := contract.Exchange{
		Method: req.Method, Path: req.URL.Path,
		Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"),
		// A plugin newer than core may add fields; tests catch undocumented ones.
		Open: true,
	}
	if p, ok := k.lookup(t.name); ok {
		x.Provides = p.Provides
		if p.Mount != "" {
			x.API = &contract.API{Mount: p.Mount}
			if p.OpenAPI != "" {
				x.API.Skip = []string{p.OpenAPI}
				if x.API.Doc = k.apiDoc(t, req, p); x.API.Doc == nil {
					x.API = nil // its document cannot be read: leave its API unchecked
				}
			}
		}
	}
	if contract.NeedsBody(x.ContentType) && req.Method != http.MethodHead && resp.StatusCode != http.StatusNotModified {
		if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
			return resp // a compressed body is not decoded here
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		rest := resp.Body
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), rest), rest}
		if err != nil || len(body) > maxBody {
			return resp // unreadable or too large to check: passed on as it is
		}
		x.Body = body
	}
	doc, err := k.contracts.Check(x)
	if err == nil {
		return resp
	}
	k.violations.WithLabelValues(t.name, doc).Inc()
	k.log.Warn("contract violation", "plugin", t.name, "document", doc, "error", err,
		"request_id", req.Header.Get("X-Request-Id"), "enforced", k.enforce)
	if !k.enforce {
		return resp
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	body := []byte(fmt.Sprintf(`{"error":{"code":"contract_violation","message":"plugin %s answered outside its contract"}}`, t.name))
	return &http.Response{
		Status:        "502 Bad Gateway",
		StatusCode:    http.StatusBadGateway,
		Proto:         resp.Proto,
		ProtoMajor:    resp.ProtoMajor,
		ProtoMinor:    resp.ProtoMinor,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

// apiDoc returns the plugin's API document, fetched from it once per version
// with the token of the request being checked; nil when it cannot be read.
func (k *Checker) apiDoc(t *transport, req *http.Request, p Plugin) *openapitest.Doc {
	key := p.Version + " " + p.OpenAPI
	k.mu.Lock()
	a := k.apis[t.name]
	if a == nil {
		a = &apiDoc{}
		k.apis[t.name] = a
	}
	k.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.key == key && (a.doc != nil || time.Since(a.at) < docRetry) {
		return a.doc
	}
	a.key, a.at = key, time.Time{}
	doc, err := k.fetch(t, req, p)
	if err != nil {
		a.at = time.Now()
		k.log.Warn("contract check: cannot read the plugin's API document; its API is not checked", "plugin", t.name, "error", err)
	} else if errs := doc.Lint(); len(errs) > 0 {
		k.log.Warn("contract check: the plugin's API document breaks the rules", "plugin", t.name, "problems", fmt.Sprint(errs))
	}
	a.doc = doc
	return doc
}

func (k *Checker) fetch(t *transport, req *http.Request, p Plugin) (*openapitest.Doc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), docTimeout)
	defer cancel()
	u := *req.URL
	u.Path, u.RawPath, u.RawQuery = "/api"+strings.TrimRight(p.Mount, "/")+p.OpenAPI, "", ""
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", req.Header.Get("Authorization"))
	resp, err := t.inner.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u.Path, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDoc))
	if err != nil {
		return nil, err
	}
	return openapitest.Parse(b)
}
