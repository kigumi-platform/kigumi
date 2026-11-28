package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// credentials is what kigumi auth login keeps: a login per server, keyed by the
// server's normalised URL, and the server commands use by default.
type credentials struct {
	Default string                  `json:"default,omitempty"`
	Servers map[string]*storedLogin `json:"servers"`
}

// storedLogin is the API token a login got, as cli-login.v1 token answered:
// what the person approved, which may be less than was asked for.
type storedLogin struct {
	Token       string    `json:"token"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	User        loginUser `json:"user"`
	Scopes      []string  `json:"scopes"`
	Permissions []string  `json:"permissions,omitempty"`
	Expires     time.Time `json:"expires"`
}

type loginUser struct {
	Sub  string `json:"sub"`
	Name string `json:"name,omitempty"`
}

// who names the user for people: their name, else their sub.
func (u loginUser) who() string {
	if u.Name != "" {
		return u.Name
	}
	return u.Sub
}

// configDir is where the CLI keeps its files: KIGUMI_CONFIG_DIR, else the
// user's configuration directory's kigumi.
func configDir() (string, error) {
	if d := os.Getenv("KIGUMI_CONFIG_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "kigumi"), nil
}

func credentialsPath() (string, error) {
	d, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "credentials.json"), nil
}

// loadCredentials reads the credentials file; a missing one is no logins.
// Like ssh with a private key, it refuses a file that others may read or
// write, since anyone who can read it holds the tokens.
func loadCredentials() (*credentials, error) {
	path, err := credentialsPath()
	if err != nil {
		return nil, err
	}
	c := &credentials{Servers: map[string]*storedLogin{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if runtime.GOOS != "windows" {
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if mode := st.Mode().Perm(); mode&0o077 != 0 {
			return nil, fmt.Errorf("%s is accessible by others (mode %04o), so kigumi will not use the tokens in it; make it yours alone with: chmod 600 %s", path, mode, path)
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if c.Servers == nil {
		c.Servers = map[string]*storedLogin{}
	}
	return c, nil
}

// save writes the credentials file atomically, through a file of mode 0600
// renamed over it, in a directory of mode 0700.
func (c *credentials) save() error {
	path, err := credentialsPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".credentials-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after the rename; cleans up a failed write
	if err := f.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		f.Close()
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// storedToken answers the token stored for server, a URL as given, and
// nothing for a server with no login: a token is only ever sent to the
// server that gave it. It warns on stderr of a token that ends within a
// week, and refuses one that has ended rather than send it.
func storedToken(server string, stderr io.Writer) (string, error) {
	u, err := normalizeServer(server)
	if err != nil {
		return "", err
	}
	c, err := loadCredentials()
	if err != nil {
		return "", err
	}
	l := c.Servers[u]
	if l == nil {
		return "", nil
	}
	now := time.Now()
	if msg := expiryNotice(u, l, now); msg != "" {
		if !l.Expires.After(now) {
			return "", errors.New(strings.TrimPrefix(msg, "error: "))
		}
		fmt.Fprintln(stderr, msg)
	}
	return l.Token, nil
}

// normalizeServer turns a server URL into the form logins are kept under:
// scheme://host[:port][/path], the scheme and host in lower case, without
// the scheme's default port or a trailing slash. A URL without a scheme is
// https.
func normalizeServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("server URL %q: %v", raw, err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("server URL %q: want http or https", raw)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("server URL %q: want scheme://host[:port][/path]", raw)
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// loopbackServer reports whether the server at u, a normalised URL, is on
// this machine: localhost, 127.0.0.0/8 or ::1.
func loopbackServer(u string) bool {
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	h := p.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// envToken is the API token the environment gives: KIGUMI_API_TOKEN, else
// the contents of the file KIGUMI_API_TOKEN_FILE names, such as a mounted
// secret, so a token need not be in the environment itself. "" when
// neither is set; an error for a file that cannot be read or is empty.
func envToken() (string, error) {
	if tok := os.Getenv("KIGUMI_API_TOKEN"); tok != "" {
		return tok, nil
	}
	file := os.Getenv("KIGUMI_API_TOKEN_FILE")
	if file == "" {
		return "", nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("KIGUMI_API_TOKEN_FILE: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("KIGUMI_API_TOKEN_FILE: %s is empty", file)
	}
	return tok, nil
}

// envTokenSet is whether the environment gives an API token, so the
// commands that call a kigumi use it rather than a stored login.
func envTokenSet() bool {
	return os.Getenv("KIGUMI_API_TOKEN") != "" || os.Getenv("KIGUMI_API_TOKEN_FILE") != ""
}
