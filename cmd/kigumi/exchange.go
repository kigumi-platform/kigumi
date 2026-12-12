package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const exchangeUsage = `usage: kigumi auth exchange --service-account REF (--token-file FILE | --token-env NAME | --github-actions --audience AUD)
       [--server URL] [--lifetime DURATION] [--scope S]... [--permission P]... [--github-env] [--json]

auth exchange gets a short-lived API token of a service account for a CI
job, without a stored secret: it sends a token the job's own platform
signed, such as a GitHub Actions ID token, to the kigumi at --server, else
KIGUMI_SERVER, which gives one when the platform is accepted there and a
trust rule of the account (its spec.federation) accepts the token. The
kigumi needs a plugin providing token-exchange.v1, usually auth-token.

The platform's token comes from a file (--token-file), an environment
variable (--token-env, such as GitLab's id_tokens), or, with
--github-actions, from GitHub Actions itself, for --audience (the job
needs permissions: id-token: write). Each is exchanged once.

The token is printed alone, for export KIGUMI_API_TOKEN=$(...), which the
commands that call a kigumi then use. In GitHub Actions, --github-env
instead writes KIGUMI_API_TOKEN and KIGUMI_SERVER to $GITHUB_ENV for the
job's later steps and masks the token in the job's log; nothing else is
printed. --json prints the whole answer. --lifetime (such as 15m),
--scope and --permission may only narrow what the trust rule allows. Plain
http is refused except to this machine.
`

// tokenRE is what a token may hold: printable, with no space or newline.
var tokenRE = regexp.MustCompile(`^[\x21-\x7e]+$`)

// exchangeCapability is the token-exchange.v1 browser API below a server's
// URL.
const exchangeCapability = "/api/_cap/token-exchange.v1/exchange"

var serviceAccountRE = regexp.MustCompile(`^serviceaccount:[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?/[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

// exchangeAnswer is token-exchange.v1 exchange's answer.
type exchangeAnswer struct {
	Token          string            `json:"token"`
	TokenType      string            `json:"tokenType"`
	ID             string            `json:"id"`
	Expires        time.Time         `json:"expires"`
	ExpiresIn      int               `json:"expiresIn"`
	Scopes         []string          `json:"scopes"`
	Permissions    []string          `json:"permissions,omitempty"`
	ServiceAccount map[string]string `json:"serviceAccount"`
}

// listFlags collects a repeated flag.
type listFlags []string

func (l *listFlags) String() string     { return strings.Join(*l, ",") }
func (l *listFlags) Set(v string) error { *l = append(*l, v); return nil }

// exchange runs kigumi auth exchange.
func exchange(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth exchange", flag.ContinueOnError)
	serverName := serverFlag(fs)
	account := fs.String("service-account", "", "the account to act as, serviceaccount:<namespace>/<name>")
	tokenFile := fs.String("token-file", "", "read the platform's token from this file")
	tokenEnv := fs.String("token-env", "", "read the platform's token from this environment variable")
	github := fs.Bool("github-actions", false, "ask GitHub Actions for the job's ID token, for --audience")
	audience := fs.String("audience", "", "with --github-actions, the audience the kigumi accepts, such as its URL")
	lifetime := fs.Duration("lifetime", 0, "how long the token lasts, at most what the trust rule allows (default: the rule's)")
	var scopes scopeFlags
	fs.Var(&scopes, "scope", "what the token may call, repeatable, within the rule's: <plugin>:read or <plugin>:write")
	var perms listFlags
	fs.Var(&perms, "permission", "a permission the token may be allowed, repeatable, within the rule's")
	githubEnv := fs.Bool("github-env", false, "write KIGUMI_API_TOKEN and KIGUMI_SERVER to $GITHUB_ENV and mask the token, printing nothing")
	asJSON := fs.Bool("json", false, "print the whole answer as JSON")
	code, ok := parse(fs, args, exchangeUsage, stdout, stderr)
	if !ok {
		return code
	}
	sources := 0
	for _, set := range []bool{*tokenFile != "", *tokenEnv != "", *github} {
		if set {
			sources++
		}
	}
	switch {
	case fs.NArg() > 0:
		fmt.Fprint(stderr, exchangeUsage)
		return 2
	case !serviceAccountRE.MatchString(*account):
		fmt.Fprintln(stderr, "error: --service-account is the account to act as, serviceaccount:<namespace>/<name>")
		return 2
	case sources != 1:
		fmt.Fprintln(stderr, "error: give the platform's token one way: --token-file, --token-env or --github-actions")
		return 2
	case *github != (*audience != ""):
		fmt.Fprintln(stderr, "error: --github-actions needs --audience, the audience the kigumi accepts, and --audience is only for it")
		return 2
	case *lifetime != 0 && (*lifetime < time.Minute || *lifetime > 12*time.Hour):
		fmt.Fprintln(stderr, "error: --lifetime is 1m to 12h")
		return 2
	case *githubEnv && *asJSON:
		fmt.Fprintln(stderr, "error: --github-env prints nothing; leave out --json")
		return 2
	case *githubEnv && os.Getenv("GITHUB_ENV") == "":
		fmt.Fprintln(stderr, "error: --github-env needs GITHUB_ENV, which GitHub Actions sets")
		return 2
	}
	server, err := targetServer(*serverName)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if strings.HasPrefix(server, "http://") && !loopbackServer(server) {
		fmt.Fprintf(stderr, "error: %s is plain http, which would send the tokens in clear; use https (plain http is only for this machine)\n", server)
		return 2
	}
	var subject string
	switch {
	case *tokenFile != "":
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		subject = string(b)
	case *tokenEnv != "":
		subject = os.Getenv(*tokenEnv)
	default:
		if subject, err = githubIDToken(ctx, *audience); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	if subject = strings.TrimSpace(subject); subject == "" {
		fmt.Fprintln(stderr, "error: the platform's token is empty")
		return 1
	}
	req := map[string]any{"subjectToken": subject, "serviceAccount": *account}
	if *lifetime != 0 {
		req["lifetimeSeconds"] = int(lifetime.Seconds())
	}
	if len(scopes) > 0 {
		req["scopes"] = []string(scopes)
	}
	if len(perms) > 0 {
		req["permissions"] = []string(perms)
	}
	var out exchangeAnswer
	if err := postJSON(ctx, server+exchangeCapability, req, &out); err != nil {
		var e *apiError
		switch {
		case errors.As(err, &e) && e.Code == "invalid_grant":
			fmt.Fprintf(stderr, "error: %s refused the token: %s.\nCheck that the platform is accepted there, the token's audience, and that a rule in %s's spec.federation matches its claims; the server logs why (token exchange refused).\n", server, e.Message, *account)
		case errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Code == "capability_reserved"):
			fmt.Fprintf(stderr, "error: %s cannot exchange tokens (no plugin provides token-exchange.v1)\n", server)
		default:
			fmt.Fprintf(stderr, "error: cannot exchange the token at %s: %v\n", server, err)
		}
		return 1
	}
	// The token goes into $GITHUB_ENV and a workflow command, one per line:
	// a newline from a server gone wrong must not set other variables, such
	// as BASH_ENV, for the job's later steps.
	if len(out.Token) > 4096 || !tokenRE.MatchString(out.Token) || strings.ContainsAny(server, "\r\n") {
		fmt.Fprintf(stderr, "error: %s answered a malformed token\n", server)
		return 1
	}
	switch {
	case *githubEnv:
		f, err := os.OpenFile(os.Getenv("GITHUB_ENV"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "::add-mask::%s\n", out.Token)
		_, err = fmt.Fprintf(f, "KIGUMI_API_TOKEN=%s\nKIGUMI_SERVER=%s\n", out.Token, server)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stderr, "Exchanged for a token of %s until %s.\n", out.ServiceAccount["sub"], out.Expires.UTC().Format(time.RFC3339))
	case *asJSON:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(out)
	default:
		fmt.Fprintln(stdout, out.Token)
	}
	return 0
}

// githubIDToken asks GitHub Actions for the job's OpenID Connect token for
// audience, as actions/core's getIDToken does.
func githubIDToken(ctx context.Context, audience string) (string, error) {
	reqURL, bearer := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	if reqURL == "" || bearer == "" {
		return "", errors.New("not in a GitHub Actions job that may ask for an ID token: give the job permissions: id-token: write")
	}
	u, err := url.Parse(reqURL)
	if err != nil {
		return "", fmt.Errorf("ACTIONS_ID_TOKEN_REQUEST_URL: %v", err)
	}
	// The request token goes with it, so never in clear but to this machine.
	if u.Scheme != "https" && !(u.Scheme == "http" && loopbackServer(reqURL)) {
		return "", errors.New("ACTIONS_ID_TOKEN_REQUEST_URL is not https")
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	r.Header.Set("Authorization", "Bearer "+bearer)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", userAgent())
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(r)
	if err != nil {
		return "", fmt.Errorf("cannot get the job's ID token from GitHub: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Value string `json:"value"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub answered %d for the job's ID token", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Value == "" {
		return "", errors.New("GitHub answered no ID token")
	}
	return out.Value, nil
}
