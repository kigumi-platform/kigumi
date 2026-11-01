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

	"github.com/kigumi/kigumi/internal/manifest"
)

const (
	callTimeout  = 5 * time.Second
	maxErrorBody = 512
)

// Client talks to a single plugin's control endpoints.
type Client struct {
	name   string
	target *url.URL
	token  string
	http   *http.Client
}

// NewUnixClient returns a client that dials the plugin's unix socket.
func NewUnixClient(name, socketPath, token string) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // a unix socket must not be reached through HTTP_PROXY
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socketPath)
	}
	return &Client{
		name:   name,
		target: &url.URL{Scheme: "http", Host: "plugin.local"},
		token:  token,
		http:   &http.Client{Transport: tr},
	}
}

// NewURLClient returns a client for an externally hosted plugin.
func NewURLClient(name, rawURL, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse plugin url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("plugin url %q must be an absolute http(s) URL", rawURL)
	}
	return &Client{
		name:   name,
		target: u,
		token:  token,
		http:   &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()},
	}, nil
}

// Name returns the plugin name.
func (c *Client) Name() string { return c.name }

// Target returns the base URL for proxying.
func (c *Client) Target() *url.URL { u := *c.target; return &u }

// Transport returns the transport that reaches the plugin.
func (c *Client) Transport() http.RoundTripper { return c.http.Transport }

// Manifest fetches, parses and validates the plugin manifest.
func (c *Client) Manifest(ctx context.Context) (*manifest.Manifest, error) {
	body, err := c.do(ctx, http.MethodGet, "/_kigumi/manifest", nil)
	if err != nil {
		return nil, err
	}
	m, err := manifest.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: parse manifest: %w", c.name, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("plugin %s: invalid manifest: %w", c.name, err)
	}
	return m, nil
}

// Health returns nil only when the plugin answers 200.
func (c *Client) Health(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/_kigumi/health", nil)
	return err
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

// PostJSON POSTs in as JSON to path and decodes the 2xx JSON response into out.
func (c *Client) PostJSON(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("plugin %s: encode %s: %w", c.name, path, err)
	}
	resp, err := c.do(ctx, http.MethodPost, path, b)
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
	resp, err := c.doAs(ctx, caller, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp, out); err != nil {
		return fmt.Errorf("plugin %s: decode %s: %w", c.name, path, err)
	}
	return nil
}

// StatusError is returned when a plugin answers with an unexpected HTTP status.
type StatusError struct {
	Code int
	msg  string
}

func (e *StatusError) Error() string { return e.msg }

func (c *Client) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	return c.doAs(ctx, "", method, path, body)
}

func (c *Client) doAs(ctx context.Context, caller, method, path string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout) // never extends a shorter parent deadline
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.target.String()+path, rd)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", c.name, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if caller != "" {
		req.Header.Set("X-Kigumi-Caller", caller)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %s %s: %w", c.name, method, path, err)
	}
	defer resp.Body.Close()
	if method == http.MethodGet && path == "/_kigumi/health" {
		if resp.StatusCode != http.StatusOK {
			return nil, statusError(c.name, method, path, resp)
		}
	} else if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, statusError(c.name, method, path, resp)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: read %s: %w", c.name, path, err)
	}
	return b, nil
}

func statusError(name, method, path string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("plugin %s: %s %s: status %d: %s", name, method, path, resp.StatusCode, strings.TrimSpace(string(b)))}
}
