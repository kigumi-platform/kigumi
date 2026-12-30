package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const loginUsage = `usage: kigumi auth login [--server URL] [--device] [--scope S]... [--full-access] [--days N]

auth login signs this machine in to the kigumi at --server, else
KIGUMI_SERVER, else the one it signed in to last, as you: you approve the
request in your browser, where you are signed in, and kigumi keeps the
API token it gets for that kigumi only, for the commands that call it;
the last one signed in to is the one they call by default. The kigumi
needs a plugin providing cli-login.v1, usually the one that keeps API
tokens; without one, make a token in its web UI and export it as
KIGUMI_API_TOKEN.

By default the browser opens here and comes back to kigumi on a loopback
address. With --device, or on its own over SSH (SSH_CONNECTION or SSH_TTY
set) or on Linux and BSD without a display (DISPLAY and WAYLAND_DISPLAY
unset, outside WSL), kigumi shows a code to enter at an address you open
on any device instead.

The token may only read (--scope '*:read') unless you ask for more.
--scope is repeatable and takes scopes as API tokens have them:
<plugin>:read or <plugin>:write, where the plugin may also be core (core's
own API) or * (every plugin), such as catalog:write, core:read or *:read.
--full-access asks for a token without scopes, which may do everything you
can, in every plugin. On the approval page you may approve less than is
asked, never more; kigumi prints what was approved. Plain http is
refused except to this machine (localhost, 127.0.0.0/8, ::1), so a token
never travels in clear.

Logins are kept in credentials.json under KIGUMI_CONFIG_DIR, else the
user's configuration directory's kigumi (such as ~/.config/kigumi), mode
0600; kigumi refuses the file when others may read it.
`

const logoutUsage = `usage: kigumi auth logout [--server URL] [--local]

auth logout ends the token kigumi auth login stored for the kigumi at
--server, else KIGUMI_SERVER, else the one signed in to last, and forgets
it. When the server cannot be reached or
refuses, the login is kept; --local forgets it here without ending it, so
the token works until it expires or you end it in the web UI.
KIGUMI_API_TOKEN is never touched.
`

const authUsage = `usage: kigumi auth <subcommand> [flags]

subcommands:
  login     sign this machine in to a kigumi as you, for the commands that call it
  logout    end a login's token and forget it
  status    show a login and whether its token works
  exchange  get a service account's token for a CI job, for its platform's token

kigumi auth <subcommand> --help shows its flags.
`

const authStatusUsage = `usage: kigumi auth status [--server URL] [--json]

auth status shows the login kigumi auth login stored for the kigumi at
--server, else KIGUMI_SERVER, else the one signed in to last: the token's
name, scopes and expiry, and who the kigumi says it acts as. Exits 1 when
there is no login or the token no longer works.
`

// loginCapability is the cli-login.v1 browser API below a server's URL.
const loginCapability = "/api/_cap/cli-login.v1/"

// openBrowser opens url in the user's browser; tests replace it.
var openBrowser = func(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// serverSecond is a second of the server's expiresIn and interval; tests
// shorten it.
var serverSecond = time.Second

// wantDevice reports whether login uses the device flow when not asked:
// over SSH, where the browser is elsewhere, and on Linux and BSD without a
// display, where nothing can open one. WSL opens the Windows browser.
func wantDevice() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	switch runtime.GOOS {
	case "darwin", "windows", "android", "ios":
		return false
	}
	if os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		return false
	}
	return os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
}

// scopeFlags collects repeated --scope flags.
type scopeFlags []string

func (s *scopeFlags) String() string { return strings.Join(*s, ",") }
func (s *scopeFlags) Set(v string) error {
	if !scopeRE.MatchString(v) {
		return fmt.Errorf("want <plugin>:read or <plugin>:write, the plugin core or * also, such as catalog:read or *:read (--full-access asks for full access)")
	}
	*s = append(*s, v)
	return nil
}

// scopeRE is a scope as API tokens take it.
var scopeRE = regexp.MustCompile(`^(\*|[a-z][a-z0-9-]{0,62}):(read|write)$`)

// loginStart is cli-login.v1 start's request.
type loginStart struct {
	Flow   string `json:"flow"`
	Client struct {
		Name    string `json:"name"`
		Version string `json:"version,omitempty"`
		Host    string `json:"host"`
	} `json:"client"`
	RedirectURI         string   `json:"redirectUri,omitempty"`
	State               string   `json:"state,omitempty"`
	CodeChallenge       string   `json:"codeChallenge"`
	CodeChallengeMethod string   `json:"codeChallengeMethod"`
	Scopes              []string `json:"scopes"`
	ExpiresInDays       int      `json:"expiresInDays,omitempty"`
}

// loginStarted is its answer.
type loginStarted struct {
	LoginID                 string `json:"loginId"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
	AuthorizeURL            string `json:"authorizeUrl"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
}

// loginTokenRequest is cli-login.v1 token's request.
type loginTokenRequest struct {
	LoginID      string `json:"loginId"`
	CodeVerifier string `json:"codeVerifier"`
	Code         string `json:"code,omitempty"`
}

// apiError is an error answer of the server's.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("kigumi answered %d %s", e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("kigumi answered %d %s: %s: %s", e.Status, http.StatusText(e.Status), e.Code, e.Message)
}

// noLoginProvider reports whether err says the server cannot sign the CLI
// in: no plugin provides cli-login.v1, or core is older than it.
func noLoginProvider(err error) bool {
	var e *apiError
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Code == "capability_reserved")
}

// postJSON posts in to url and decodes a 200 answer into out; any other
// answer is an *apiError.
func postJSON(ctx context.Context, url string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	return doJSON(r, out)
}

// userAgent names the CLI on every request to a server, as the person
// approving a login sees it.
func userAgent() string {
	return "kigumi/" + version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
}

// doJSON sends r and decodes a 2xx answer, such as 200 or 201, into out;
// any other answer is an *apiError.
func doJSON(r *http.Request, out any) error {
	r.Header.Set("User-Agent", userAgent())
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(raw, &e)
		return &apiError{resp.StatusCode, e.Error.Code, e.Error.Message}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("cannot read the answer: %v", err)
	}
	return nil
}

// randomString is n random bytes, base64url without padding.
func randomString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// clientHost is this machine's name for the person approving, at most 64
// bytes.
func clientHost() string {
	h, _ := os.Hostname()
	if h == "" {
		h = "unknown"
	}
	return h[:min(len(h), 64)]
}

// resolveOnServer makes ref, a path on kigumi or an absolute URL, absolute
// against base.
func resolveOnServer(base, ref string) (string, error) {
	b, err := url.Parse(base + "/")
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("the server returned a bad URL %q", ref)
	}
	out := b.ResolveReference(r)
	if out.Scheme != "http" && out.Scheme != "https" {
		return "", fmt.Errorf("the server returned a bad URL %q", ref)
	}
	return out.String(), nil
}

// login runs kigumi auth login.
func login(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
	serverName := serverFlag(fs)
	device := fs.Bool("device", false, "show a code to enter on any device instead of opening a browser here")
	var scopes scopeFlags
	fs.Var(&scopes, "scope", "what the token may call, repeatable: <plugin>:read or <plugin>:write, the plugin core or * also (default *:read)")
	full := fs.Bool("full-access", false, "ask for a token without scopes, which may do everything you can, in every plugin")
	days := fs.Int("days", 0, "how many days the token lasts (default: the server's)")
	code, ok := parse(fs, args, loginUsage, stdout, stderr)
	if !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprint(stderr, loginUsage)
		return 2
	}
	if *full && len(scopes) > 0 {
		fmt.Fprintln(stderr, "error: --full-access asks for no scopes; leave out --scope")
		return 2
	}
	if *days < 0 {
		fmt.Fprintln(stderr, "error: --days must be at least 1")
		return 2
	}
	server, err := targetServer(*serverName)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if strings.HasPrefix(server, "http://") && !loopbackServer(server) {
		fmt.Fprintf(stderr, "error: %s is plain http, which would send the token in clear; use https (plain http is only for this machine)\n", server)
		return 2
	}

	req := loginStart{CodeChallengeMethod: "S256", ExpiresInDays: *days}
	req.Client.Name, req.Client.Version, req.Client.Host = "kigumi CLI", version, clientHost()
	switch {
	case *full:
		req.Scopes = []string{}
	case len(scopes) > 0:
		req.Scopes = scopes
	default:
		req.Scopes = []string{"*:read"}
	}
	verifier := randomString(32)
	sum := sha256.Sum256([]byte(verifier))
	req.CodeChallenge = base64.RawURLEncoding.EncodeToString(sum[:])

	var tok loginToken
	if *device || wantDevice() {
		err = deviceLogin(ctx, server, req, verifier, &tok, stdout)
	} else {
		err = loopbackLogin(ctx, server, req, verifier, &tok, stdout)
	}
	switch {
	case noLoginProvider(err):
		fmt.Fprintf(stderr, "error: %s cannot sign the command line in (no plugin provides cli-login.v1); make an API token in its web UI and export it as KIGUMI_API_TOKEN\n", server)
		return 1
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "login canceled")
		return 1
	case err != nil:
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	c, err := loadCredentials()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	c.Servers[server] = &storedLogin{Token: tok.Token, ID: tok.ID, Name: tok.Name, User: tok.User, Scopes: tok.Scopes, Permissions: tok.Permissions, Expires: tok.Expires}
	c.Default = server
	if err := c.save(); err != nil {
		fmt.Fprintln(stderr, "error: keep the login:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Signed in to %s as %s.\n\nToken:   %s\nScopes:  %s\n", server, tok.User.who(), tok.Name, scopeText(tok.Scopes))
	if len(tok.Permissions) > 0 {
		fmt.Fprintf(stdout, "Permissions: %s\n", permissionText(tok.Permissions))
	}
	fmt.Fprintf(stdout, "Expires: %s\n", tok.Expires.Local().Format("2006-01-02"))
	if less := narrower(req, tok, time.Now()); len(less) > 0 {
		fmt.Fprintf(stdout, "\nAuthorized less than asked:\n  - %s\n", strings.Join(less, "\n  - "))
	}
	return 0
}

// scopeText is scopes for people: full access when there are none.
func scopeText(scopes []string) string {
	if len(scopes) == 0 {
		return "full access"
	}
	return strings.Join(scopes, ", ")
}

// permissionText is a permission list for people: no limit when there is
// none.
func permissionText(perms []string) string {
	if len(perms) == 0 {
		return "not limited"
	}
	return strings.Join(perms, ", ")
}

// narrower says where the token approved is less than req asked for, as
// the person may approve: other scopes, a permission list, a shorter life.
func narrower(req loginStart, tok loginToken, now time.Time) []string {
	var out []string
	if a, b := slices.Sorted(slices.Values(req.Scopes)), slices.Sorted(slices.Values(tok.Scopes)); !slices.Equal(a, b) {
		out = append(out, "scopes "+scopeText(tok.Scopes)+" instead of "+scopeText(req.Scopes))
	}
	if len(tok.Permissions) > 0 {
		out = append(out, "limited to permissions "+permissionText(tok.Permissions))
	}
	// A day's slack: the provider may count days from the request or round
	// them.
	if req.ExpiresInDays > 0 && tok.Expires.Before(now.Add(time.Duration(req.ExpiresInDays-1)*24*time.Hour)) {
		out = append(out, fmt.Sprintf("expires %s instead of in %s", tok.Expires.Local().Format("2006-01-02"), count(req.ExpiresInDays, "day", "days")))
	}
	return out
}

// loginToken is cli-login.v1 token's answer.
type loginToken struct {
	Token       string    `json:"token"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Expires     time.Time `json:"expires"`
	Scopes      []string  `json:"scopes"`
	Permissions []string  `json:"permissions"`
	User        loginUser `json:"user"`
}

// loopbackLogin signs in by RFC 8252: the browser comes back to a
// listener on 127.0.0.1 with the code.
func loopbackLogin(ctx context.Context, server string, req loginStart, verifier string, out *loginToken, stdout io.Writer) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	req.Flow = "loopback"
	req.RedirectURI = fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	req.State = randomString(32)
	var started loginStarted
	if err := postJSON(ctx, server+loginCapability+"start", req, &started); err != nil {
		return startError(server, err)
	}
	authorize, err := resolveOnServer(server, started.AuthorizeURL)
	if err != nil {
		return err
	}

	answers := make(chan answer, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		// Anything without this login's state, such as another page's
		// request to this port, is not the answer and changes nothing.
		if r.URL.Path != "/callback" || q.Get("state") != req.State {
			http.Error(w, "This is not the sign-in kigumi is waiting for.", http.StatusBadRequest)
			return
		}
		a := answer{code: q.Get("code"), err: q.Get("error"), done: make(chan string, 1)}
		if a.code == "" && a.err == "" {
			a.err = "no code"
		}
		select {
		case answers <- a:
		default:
			http.Error(w, "This sign-in was answered already.", http.StatusConflict)
			return
		}
		// The browser waits until kigumi holds its token or knows why
		// not, then goes back to the server's page, which says so.
		outcome := resultFailed
		select {
		case outcome = <-a.done:
		case <-time.After(time.Minute):
		case <-r.Context().Done():
			return
		}
		// authorize is the server's page this sign-in began at.
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
		http.Redirect(w, r, withResult(authorize, outcome), http.StatusSeeOther)
	})}
	go srv.Serve(ln)
	defer func() {
		// Lets the browser have its page before the listener goes.
		sctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()

	fmt.Fprintf(stdout, "Opening %s in your browser…\nIf it does not open, open that address yourself.\n", authorize)
	if err := openBrowser(authorize); err != nil {
		fmt.Fprintf(stdout, "(could not open a browser: %v)\n", err)
	}
	fmt.Fprint(stdout, "Waiting for you to authorize it… (Ctrl-C to cancel)\n\n")
	wait := time.NewTimer(time.Duration(started.ExpiresIn) * serverSecond)
	defer wait.Stop()
	var a answer
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wait.C:
		return errors.New("the sign-in expired before it was authorized; run kigumi auth login again")
	case a = <-answers:
	}
	switch {
	case a.err == "access_denied":
		a.done <- resultDenied
		return errors.New("the sign-in was denied")
	case a.code == "":
		a.done <- resultFailed
		return fmt.Errorf("the sign-in failed: %s", a.err)
	}
	if err := tokenError(postJSON(ctx, server+loginCapability+"token", loginTokenRequest{LoginID: started.LoginID, CodeVerifier: verifier, Code: a.code}, out)); err != nil {
		a.done <- resultFailed
		return err
	}
	a.done <- resultSignedIn
	return nil
}

// answer is what the browser brought back to a loopback login: the code,
// or the error, and where to say how it ended, for the browser's page.
type answer struct {
	code, err string
	done      chan string
}

// The outcomes a loopback login sends the browser back to authorizeUrl
// with, as ?result= (cli-login.v1 LoginResult), so the server's page says
// how it ended.
const (
	resultSignedIn = "signed-in"
	resultDenied   = "denied"
	resultFailed   = "failed"
)

var loginResults = []string{resultSignedIn, resultDenied, resultFailed}

// withResult is authorize with the outcome as its only query.
func withResult(authorize, outcome string) string {
	u, err := url.Parse(authorize)
	if err != nil {
		return authorize
	}
	u.RawQuery = url.Values{"result": {outcome}}.Encode()
	u.Fragment = ""
	return u.String()
}

// deviceLogin signs in by RFC 8628: the person enters a code at an address
// on any device while kigumi asks for the token.
func deviceLogin(ctx context.Context, server string, req loginStart, verifier string, out *loginToken, stdout io.Writer) error {
	req.Flow = "device"
	var started loginStarted
	if err := postJSON(ctx, server+loginCapability+"start", req, &started); err != nil {
		return startError(server, err)
	}
	verify, err := resolveOnServer(server, started.VerificationURI)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "To sign in, open this page on any device:\n\n    %s\n\nand enter the code:\n\n%s\n", verify, codeBox(started.UserCode))
	if started.VerificationURIComplete != "" {
		if complete, err := resolveOnServer(server, started.VerificationURIComplete); err == nil {
			fmt.Fprintf(stdout, "Or open %s, which has the code in it.\n", complete)
		}
	}
	interval := time.Duration(max(started.Interval, 1)) * serverSecond
	deadline := time.Now().Add(time.Duration(started.ExpiresIn) * serverSecond)
	fmt.Fprintf(stdout, "The code works until %s.\nWaiting for you to authorize it… (Ctrl-C to cancel)\n\n", deadline.Format("15:04"))
	for {
		if time.Now().After(deadline) {
			return errors.New("the sign-in expired before it was authorized; run kigumi auth login again")
		}
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		err := postJSON(ctx, server+loginCapability+"token", loginTokenRequest{LoginID: started.LoginID, CodeVerifier: verifier}, out)
		var e *apiError
		if errors.As(err, &e) && e.Status == http.StatusBadRequest {
			switch e.Code {
			case "authorization_pending":
				continue
			case "slow_down":
				interval += 5 * serverSecond
				continue
			}
		}
		return tokenError(err)
	}
}

// startError says what a refused start means for the person, such as
// asking for more days than the server allows (400 with its message).
func startError(server string, err error) error {
	var e *apiError
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest && e.Status != http.StatusTooManyRequests || e.Message == "" {
		return err
	}
	return fmt.Errorf("%s refused to start the sign-in: %s (%s)", server, e.Message, e.Code)
}

// expiryWarn is how close to its end a stored token is warned of.
const expiryWarn = 7

// daysLeft is the calendar days, here, from now to t.
func daysLeft(t, now time.Time) int {
	y, m, d := t.Local().Date()
	ny, nm, nd := now.Local().Date()
	return int(time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Sub(time.Date(ny, nm, nd, 12, 0, 0, 0, time.UTC)).Hours() / 24)
}

// expiryNotice warns of a stored token that has ended or ends within
// expiryWarn days, and is empty otherwise.
func expiryNotice(server string, l *storedLogin, now time.Time) string {
	date := l.Expires.Local().Format("2006-01-02")
	if !l.Expires.After(now) {
		return fmt.Sprintf("error: your kigumi sign-in for %s expired on %s; run kigumi auth login --server %s to sign in again", server, date, server)
	}
	days := daysLeft(l.Expires, now)
	if days >= expiryWarn {
		return ""
	}
	when := "in " + count(days, "day", "days")
	switch days {
	case 0:
		when = "today"
	case 1:
		when = "tomorrow"
	}
	return fmt.Sprintf("warning: your kigumi sign-in for %s expires %s (%s); run kigumi auth login --server %s to renew", server, when, date, server)
}

// tokenError says what a refused token request means for the person.
func tokenError(err error) error {
	var e *apiError
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return err
	}
	switch e.Code {
	case "access_denied":
		return errors.New("the sign-in was denied")
	case "expired_token":
		return errors.New("the sign-in expired before it was authorized; run kigumi auth login again")
	case "invalid_grant":
		return errors.New("the server no longer knows this sign-in (it ended, or was answered already); run kigumi auth login again")
	}
	if e.Message != "" {
		return fmt.Errorf("the sign-in failed: %s (%s)", e.Message, e.Code)
	}
	return err
}

// logout runs kigumi auth logout.
func logout(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth logout", flag.ContinueOnError)
	serverName := serverFlag(fs)
	local := fs.Bool("local", false, "only forget the login here, leaving its token working")
	code, ok := parse(fs, args, logoutUsage, stdout, stderr)
	if !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprint(stderr, logoutUsage)
		return 2
	}
	if envTokenSet() {
		fmt.Fprintln(stderr, "note: KIGUMI_API_TOKEN or KIGUMI_API_TOKEN_FILE is set; logout only ends logins kigumi auth login stored, never that token")
	}
	c, server, l, code := storedLoginFor(*serverName, stderr)
	if l == nil {
		return code
	}
	revoked := false
	if !*local {
		var out struct {
			Revoked bool `json:"revoked"`
		}
		if err := postJSON(ctx, server+loginCapability+"logout", map[string]string{"token": l.Token}, &out); err != nil {
			fmt.Fprintf(stderr, "error: cannot end the token at %s: %v\nThe login is kept. kigumi auth logout --local --server %s forgets it here only; the token then works until it expires or you end it in the web UI.\n", server, err, server)
			return 1
		}
		revoked = out.Revoked
	}
	delete(c.Servers, server)
	if c.Default == server {
		c.Default = ""
		for _, s := range slices.Sorted(maps.Keys(c.Servers)) {
			c.Default = s
			break
		}
	}
	if err := c.save(); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	switch {
	case *local:
		fmt.Fprintf(stdout, "Forgot the login to %s. Token %s still works until %s.\n", server, l.Name, l.Expires.Local().Format("2006-01-02"))
	case revoked:
		fmt.Fprintf(stdout, "Signed out of %s. Token %s ended.\n", server, l.Name)
	default:
		fmt.Fprintf(stdout, "Signed out of %s. The server had already ended token %s.\n", server, l.Name)
	}
	return 0
}

// storedLoginFor finds the login for the kigumi targetServer names.
// With none, it says so and answers the exit code.
func storedLoginFor(flag string, stderr io.Writer) (c *credentials, server string, l *storedLogin, code int) {
	c, err := loadCredentials()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return nil, "", nil, 1
	}
	if server, err = targetServer(flag); errors.Is(err, errNoServer) {
		fmt.Fprintln(stderr, "Not logged in to any kigumi. Sign in with: kigumi auth login --server <url>")
		return nil, "", nil, 1
	} else if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return nil, "", nil, 2
	}
	if l = c.Servers[server]; l == nil {
		fmt.Fprintf(stderr, "Not logged in to %s. Sign in with: %s\n", server, signInHint(server))
		return nil, "", nil, 1
	}
	return c, server, l, 0
}

// authCmd runs kigumi auth <subcommand>.
func authCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "login":
			return login(ctx, args[1:], stdout, stderr)
		case "logout":
			return logout(ctx, args[1:], stdout, stderr)
		case "status":
			return authStatus(ctx, args[1:], stdout, stderr)
		case "exchange":
			return exchange(ctx, args[1:], stdout, stderr)
		}
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, authUsage)
		return 0
	}
	fmt.Fprint(stderr, authUsage)
	return 2
}

// authStatus shows the stored login for a server and whether its token
// still works, as the server's /_kigumi/me says.
func authStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth status", flag.ContinueOnError)
	serverName := serverFlag(fs)
	asJSON := fs.Bool("json", false, "print the login as JSON (never the token itself)")
	code, ok := parse(fs, args, authStatusUsage, stdout, stderr)
	if !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprint(stderr, authStatusUsage)
		return 2
	}
	if envTokenSet() {
		fmt.Fprintln(stderr, "note: KIGUMI_API_TOKEN or KIGUMI_API_TOKEN_FILE is set, so the commands that call a kigumi use it instead of a stored login")
	}
	_, server, l, code := storedLoginFor(*serverName, stderr)
	if l == nil {
		return code
	}
	now := time.Now()
	// out is the answer, as --json prints it; it never holds the token.
	out := struct {
		Server      string    `json:"server"`
		TokenID     string    `json:"tokenId"`
		TokenName   string    `json:"tokenName"`
		Scopes      []string  `json:"scopes"`
		Permissions []string  `json:"permissions"`
		Expires     time.Time `json:"expires"`
		Works       bool      `json:"works"`
		User        string    `json:"user,omitempty"`
		UserName    string    `json:"userName,omitempty"`
	}{Server: server, TokenID: l.ID, TokenName: l.Name, Scopes: append([]string{}, l.Scopes...), Permissions: append([]string{}, l.Permissions...), Expires: l.Expires}
	print := func() {
		if *asJSON {
			b, _ := json.Marshal(out)
			stdout.Write(append(b, '\n'))
		}
	}
	text := func(format string, a ...any) {
		if !*asJSON {
			fmt.Fprintf(stdout, format, a...)
		}
	}
	expires := l.Expires.Local().Format("2006-01-02")
	if days := daysLeft(l.Expires, now); l.Expires.After(now) {
		expires += fmt.Sprintf(" (%s left)", count(days, "day", "days"))
	} else {
		expires += " (expired)"
	}
	text("Server:  %s\nToken:   %s (%s)\nScopes:  %s\n", server, l.Name, l.ID, scopeText(l.Scopes))
	if len(l.Permissions) > 0 {
		text("Permissions: %s\n", permissionText(l.Permissions))
	}
	text("Expires: %s\n", expires)
	if msg := expiryNotice(server, l, now); msg != "" {
		text("\n%s\n\n", msg)
		if !l.Expires.After(now) {
			print()
			return 1
		}
	}

	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/_kigumi/me", nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r.Header.Set("Authorization", "Bearer "+l.Token)
	var me struct {
		User *struct {
			Sub   string `json:"sub"`
			Name  string `json:"name"`
			Guest bool   `json:"guest"`
		} `json:"user"`
	}
	err = doJSON(r, &me)
	var e *apiError
	switch {
	case errors.As(err, &e) && e.Status == http.StatusUnauthorized, err == nil && (me.User == nil || me.User.Guest):
		text("User:    none, the token no longer works. Sign in again with: %s\n", signInHint(server))
		print()
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "error: cannot ask %s who the token is: %v\n", server, err)
		return 1
	}
	out.Works, out.User, out.UserName = true, me.User.Sub, me.User.Name
	who := me.User.Sub
	if me.User.Name != "" {
		who = me.User.Name + " (" + me.User.Sub + ")"
	}
	text("User:    %s\n", who)
	print()
	return 0
}

// codeBox is a user code framed, so it stands out among the lines around
// it, as the page shows it a box per letter.
func codeBox(code string) string {
	bar := strings.Repeat("─", utf8.RuneCountInString(code)+2)
	return "    ┌" + bar + "┐\n    │ " + code + " │\n    └" + bar + "┘\n"
}
