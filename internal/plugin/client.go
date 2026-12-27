// Package plugin provides core's client for plugin control endpoints.
package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/prometheus/common/expfmt"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

const (
	callTimeout  = 5 * time.Second
	maxErrorBody = 512
	maxBody      = 1 << 20 // largest control or auth answer core reads
	maxMetrics   = 8 << 20 // largest metrics answer core reads
	// HeaderTimeout bounds how long core waits for a plugin to start
	// answering a request it forwards; the body, as an event stream's, may
	// then take as long as it does. A plugin with longer work answers
	// 202 and lets the caller poll.
	HeaderTimeout = 60 * time.Second
	dialTimeout   = 5 * time.Second
	// socketHost stands for a plugin's unix socket in URLs.
	socketHost = "plugin.local"
	// CoreCaller is X-Kigumi-Caller on calls core makes on its own behalf.
	CoreCaller = "kigumi"
	// TrustRootHeader is "true" on a call from the trust root: core, or a
	// plugin that provides auth.v1, permission.v1 or catalog.v1. A provider
	// may take what such a caller says as true, such as the attributes of a
	// catalog entity the catalog sends; from any other caller it reads them
	// itself. Core sets it, and drops any a caller sends.
	TrustRootHeader = "X-Kigumi-Trust-Root"
	// TimeoutHeader says how many milliseconds the plugin has to start its
	// answer, what it calls meanwhile included. Then core gives up on it.
	TimeoutHeader = "X-Kigumi-Timeout-Ms"
)

// TrustRootCapabilities are the capabilities whose providers are the trust
// root, which policies rest on (the permission provider reads its policies
// from the catalog): their calls are plain system calls, and kigumi.yml
// confirms each of them with plugins[].trustRoot.
var TrustRootCapabilities = []string{"auth.v1", "permission.v1", "catalog.v1"}

// transport is the base transport to a plugin.
func transport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = HeaderTimeout
	return tr
}

// Client talks to a single plugin's control endpoints.
type Client struct {
	name   string
	target *url.URL
	token  string
	http   *http.Client
	set    *replicaSet // nil when the plugin is one place to call
}

// NewUnixClient returns a client that dials the plugin's unix socket.
func NewUnixClient(name, socketPath, token string) *Client {
	tr := transport()
	tr.Proxy = nil // a unix socket must not be reached through HTTP_PROXY
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "unix", socketPath)
	}
	return &Client{
		name:   name,
		target: &url.URL{Scheme: "http", Host: socketHost},
		token:  token,
		http:   &http.Client{Transport: tr},
	}
}

// NewURLClient returns a client for an externally hosted plugin, which may
// run as several replicas.
func NewURLClient(name, rawURL, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse plugin url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("plugin url %q must be an absolute http(s) URL", rawURL)
	}
	c := &Client{name: name, target: u, token: token, http: &http.Client{Transport: transport()}, set: newReplicaSet(name, u, token)}
	if c.set != nil {
		c.http.Transport = c.set
	}
	return c, nil
}

// Name returns the plugin name.
func (c *Client) Name() string { return c.name }

// Target returns the base URL for proxying.
func (c *Client) Target() *url.URL { u := *c.target; return &u }

// Elsewhere says whether the plugin runs elsewhere (plugins[].url), where
// other replicas of core call it too.
func (c *Client) Elsewhere() bool { return c.target.Host != socketHost }

// Transport returns the transport that reaches the plugin.
func (c *Client) Transport() http.RoundTripper { return c.http.Transport }

// WrapTransport routes every request to the plugin, core's own calls and
// proxied traffic alike, through wrap's round tripper. Call it before the
// client is used.
func (c *Client) WrapTransport(wrap func(http.RoundTripper) http.RoundTripper) {
	c.http.Transport = wrap(c.http.Transport)
	if c.set != nil {
		c.set.wraps = append(c.set.wraps, wrap) // for core's calls to one replica
	}
}

// BadManifestError is a manifest the plugin served but core cannot use: it
// does not parse or is invalid. Asking again gets the same answer, so it is
// not retried.
type BadManifestError struct{ err error }

func (e *BadManifestError) Error() string { return e.err.Error() }
func (e *BadManifestError) Unwrap() error { return e.err }

// Manifest fetches, parses and validates the plugin manifest. A manifest
// that does not parse or is invalid is a *BadManifestError.
func (c *Client) Manifest(ctx context.Context) (*manifest.Manifest, error) {
	body, err := c.do(ctx, http.MethodGet, "/_kigumi/manifest", nil)
	if err != nil {
		return nil, err
	}
	m, err := manifest.Parse(body)
	if err != nil {
		return nil, &BadManifestError{fmt.Errorf("plugin %s: parse manifest: %w", c.name, err)}
	}
	if err := m.Validate(); err != nil {
		return nil, &BadManifestError{fmt.Errorf("plugin %s: invalid manifest: %w", c.name, err)}
	}
	return m, nil
}

// PushConfig sends the plugin its configuration.
func (c *Client) PushConfig(ctx context.Context, cfg map[string]any) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("plugin %s: encode config: %w", c.name, err)
	}
	_, err = c.do(ctx, http.MethodPut, "/_kigumi/config", b)
	return err
}

// PostJSON POSTs in as JSON to path and decodes the JSON response into out.
// Only a 200 answer is accepted; any other status is an error.
func (c *Client) PostJSON(ctx context.Context, path string, in, out any) error {
	return c.PostJSONAs(ctx, "", "", path, in, out)
}

// Post POSTs in as JSON to path, sending caller as X-Kigumi-Caller when
// non-empty. Any 2xx answer is accepted and its body ignored.
func (c *Client) Post(ctx context.Context, caller, path string, in any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("plugin %s: encode %s: %w", c.name, path, err)
	}
	_, err = c.request(ctx, caller, "", http.MethodPost, path, b, false)
	return err
}

// PostJSONAs is PostJSON that sends caller as X-Kigumi-Caller and identity as
// X-Kigumi-Identity, each when non-empty.
func (c *Client) PostJSONAs(ctx context.Context, caller, identity, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("plugin %s: encode %s: %w", c.name, path, err)
	}
	resp, err := c.request(ctx, caller, identity, http.MethodPost, path, b, true)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp, out); err != nil {
		return fmt.Errorf("plugin %s: decode %s: %w", c.name, path, err)
	}
	return nil
}

// GetJSON GETs path and decodes the 2xx JSON response into out. A non-2xx
// answer is returned as an error wrapping *StatusError.
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	return c.GetJSONAs(ctx, "", path, out)
}

// GetJSONAs is GetJSON that sends caller as X-Kigumi-Caller when non-empty.
func (c *Client) GetJSONAs(ctx context.Context, caller, path string, out any) error {
	resp, err := c.request(ctx, caller, "", http.MethodGet, path, nil, false)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp, out); err != nil {
		return fmt.Errorf("plugin %s: decode %s: %w", c.name, path, err)
	}
	return nil
}

// MetricsAccept is what core asks a plugin's metrics in: Prometheus's
// delimited protobuf, which keeps exemplars, else its text format, which
// every plugin serves. Names are escaped to the legacy characters in both.
var MetricsAccept = string(expfmt.NewFormat(expfmt.TypeProtoDelim)) + ";escaping=underscores;q=0.7," +
	string(expfmt.NewFormat(expfmt.TypeTextPlain)) + ";escaping=underscores;q=0.3"

// Metrics GETs the plugin's Prometheus metrics, which may be larger than a
// control answer: up to maxMetrics bytes, with the Content-Type they came
// in.
func (c *Client) Metrics(ctx context.Context) ([]byte, string, error) {
	return c.sendAccept(ctx, "", "", http.MethodGet, "/_kigumi/metrics", nil, true, maxMetrics, MetricsAccept)
}

// StatusError is returned when a plugin answers with an unexpected HTTP status.
type StatusError struct {
	Code int
	msg  string
}

func (e *StatusError) Error() string { return e.msg }

func (c *Client) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	return c.request(ctx, "", "", method, path, body, false)
}

// request sends one control call and returns the body of a successful answer:
// 200 when only200 is set, else any 2xx. The body is read up to maxBody.
func (c *Client) request(ctx context.Context, caller, identity, method, path string, body []byte, only200 bool) ([]byte, error) {
	return c.send(ctx, caller, identity, method, path, body, only200, maxBody)
}

// send is request with the body read up to limit.
func (c *Client) send(ctx context.Context, caller, identity, method, path string, body []byte, only200 bool, limit int) ([]byte, error) {
	b, _, err := c.sendAccept(ctx, caller, identity, method, path, body, only200, limit, "")
	return b, err
}

// sendAccept is send asking for the answer in accept, when given, and
// answering its Content-Type too.
func (c *Client) sendAccept(ctx context.Context, caller, identity, method, path string, body []byte, only200 bool, limit int, accept string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout) // never extends a shorter parent deadline
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.target.String()+path, rd)
	if err != nil {
		return nil, "", fmt.Errorf("plugin %s: %w", c.name, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if caller != "" {
		req.Header.Set("X-Kigumi-Caller", caller)
	}
	if caller == CoreCaller {
		req.Header.Set(TrustRootHeader, "true")
	}
	if identity != "" {
		req.Header.Set("X-Kigumi-Identity", identity)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("plugin %s: %s %s: %w", c.name, method, path, err)
	}
	defer resp.Body.Close()
	if (only200 && resp.StatusCode != http.StatusOK) || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", statusError(c.name, method, path, resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, "", fmt.Errorf("plugin %s: read %s: %w", c.name, path, err)
	}
	if len(b) > limit {
		return nil, "", fmt.Errorf("plugin %s: %s %s: response larger than %d bytes", c.name, method, path, limit)
	}
	return b, resp.Header.Get("Content-Type"), nil
}

func statusError(name, method, path string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("plugin %s: %s %s: status %d: %s", name, method, path, resp.StatusCode, strings.TrimSpace(string(b)))}
}
