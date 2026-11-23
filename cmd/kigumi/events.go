package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

const eventsUsage = `usage: kigumi events <subcommand> [flags]

subcommands:
  watch   stream events from a kigumi's event hub as they happen, like
          kubectl get events --watch; reconnects by itself
  types   list the event types the plugins publish

They call the kigumi at --server, else the one kigumi login signed in to
last, with the API token in KIGUMI_API_TOKEN, else in the file
KIGUMI_API_TOKEN_FILE names, else the one kigumi login stored for it.
Without --all, watch shows the events addressed to you, as
your browser hears them, without data; --all shows every event with its
data, for users with core.events.watch.
`

// eventsCmd runs kigumi events <subcommand>.
func eventsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "watch":
			return eventsWatch(ctx, args[1:], stdout, stderr)
		case "types":
			return eventTypes(ctx, args[1:], stdout, stderr)
		case "-h", "-help", "--help", "help":
			fmt.Fprint(stdout, eventsUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, eventsUsage)
	return 2
}

// multiFlag is a flag given any number of times.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// eventsServer is the server and token the events commands call: --server
// or the default login, and KIGUMI_API_TOKEN or the stored token.
func eventsServer(flagServer string, stderr io.Writer) (server, token string, err error) {
	server = flagServer
	if server == "" {
		c, err := loadCredentials()
		if err != nil {
			return "", "", err
		}
		if server = c.Default; server == "" {
			return "", "", errors.New("no --server, and not logged in to any kigumi; sign in with: kigumi login <url>")
		}
	}
	if server, err = normalizeServer(server); err != nil {
		return "", "", err
	}
	if token, err = envToken(); err != nil {
		return "", "", err
	}
	if token == "" {
		if token, err = storedToken(server, stderr); err != nil {
			return "", "", err
		}
	}
	return server, token, nil
}

// watchedEvent is a CloudEvent as the hub sends it.
type watchedEvent struct {
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Time            time.Time       `json:"time"`
	Subject         string          `json:"subject"`
	Data            json.RawMessage `json:"data"`
	ResourceVersion string          `json:"resourceversion"`
}

// errWatchGone is the hub's 410: the version left its window.
var errWatchGone = errors.New("gone")

func eventsWatch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("events watch", flag.ContinueOnError)
	server := fs.String("server", "", "the kigumi at `URL` (default the one kigumi login signed in to last)")
	var types multiFlag
	fs.Var(&types, "type", "only events of this `type`, or of types starting with a prefix ending in .*; repeatable")
	source := fs.String("source", "", "only events from this `plugin` (kigumi for core's own)")
	subject := fs.String("subject", "", "only events about this `subject`, such as user:default/alice")
	all := fs.Bool("all", false, "every event with its data (needs core.events.watch)")
	asJSON := fs.Bool("json", false, "print each event as a line of JSON (CloudEvents), for jq")
	from := fs.String("resource-version", "", "start after this `version` rather than now")
	if code, ok := parse(fs, args, eventsUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 0 {
		fmt.Fprint(stderr, eventsUsage)
		return 2
	}
	base, token, err := eventsServer(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	q := url.Values{"watch": {"true"}}
	if len(types) > 0 {
		q.Set("types", strings.Join(types, ","))
	}
	for k, v := range map[string]string{"source": *source, "subject": *subject} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if *all {
		q.Set("all", "true")
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	if !*asJSON {
		fmt.Fprintln(tw, "TIME\tTYPE\tSOURCE\tSUBJECT\tDATA")
		tw.Flush()
	}
	show := func(raw []byte) {
		if *asJSON {
			stdout.Write(append(raw, '\n'))
			return
		}
		var ev watchedEvent
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		data := string(ev.Data)
		if data == "" {
			data = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ev.Time.Local().Format("15:04:05"), ev.Type, ev.Source, or(ev.Subject, "-"), data)
		tw.Flush()
	}
	version := *from
	backoff := time.Second
	for {
		started := time.Now()
		v, err := watchOnce(ctx, base, token, q, version, show)
		if v != "" {
			version = v
		}
		if ctx.Err() != nil {
			return 0
		}
		switch {
		case errors.Is(err, errWatchGone):
			// Too far behind, or core restarted: what was missed is
			// gone, so carry on from now and say so.
			fmt.Fprintln(stderr, "note: events were missed (the hub restarted or this watch fell too far behind); watching from now")
			version = ""
			continue
		case err != nil:
			var api *apiError
			if errors.As(err, &api) && api.Status != http.StatusTooManyRequests && api.Status < 500 {
				fmt.Fprintln(stderr, "error:", err)
				return 1
			}
			fmt.Fprintf(stderr, "note: %v; reconnecting\n", err)
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// watchOnce holds one watch stream from version until it ends, showing
// each event, and answers the last version it had: an event's or a
// bookmark's. A nil error is a stream the hub ended, to reconnect.
func watchOnce(ctx context.Context, base, token string, q url.Values, version string, show func([]byte)) (string, error) {
	if version != "" {
		q = cloneValues(q)
		q.Set("resourceVersion", version)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_kigumi/events?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("User-Agent", userAgent())
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusGone {
		return "", errWatchGone
	}
	if resp.StatusCode != http.StatusOK {
		return "", responseError(resp, base)
	}
	last := ""
	var event, data string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			switch event {
			case "":
				if data != "" {
					show([]byte(data))
				}
			case "ready", "bookmark":
				var m struct{ ResourceVersion string }
				if json.Unmarshal([]byte(data), &m) == nil && m.ResourceVersion != "" {
					last = m.ResourceVersion
				}
			}
			event, data = "", ""
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case strings.HasPrefix(line, "id: "):
			last = strings.TrimPrefix(line, "id: ")
		}
	}
	return last, nil
}

func cloneValues(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// responseError is a hub's refusal as an *apiError, with a hint to sign
// in on 401.
func responseError(resp *http.Response, base string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(raw, &e)
	out := &apiError{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w (sign in with kigumi login %s, or set KIGUMI_API_TOKEN to an API token)", out, base)
	}
	return out
}

func eventTypes(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("events types", flag.ContinueOnError)
	server := fs.String("server", "", "the kigumi at `URL` (default the one kigumi login signed in to last)")
	if code, ok := parse(fs, args, eventsUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 0 {
		fmt.Fprint(stderr, eventsUsage)
		return 2
	}
	base, token, err := eventsServer(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_kigumi/event-types", nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r.Header.Set("User-Agent", userAgent())
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	var out struct {
		Items []struct {
			Plugin, Type, Description, Visibility string
			Subscribers                           []string
		}
	}
	if err := doJSON(r, &out); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TYPE\tPUBLISHER\tVISIBILITY\tSUBSCRIBERS\tDESCRIPTION")
	for _, t := range out.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.Type, t.Plugin, t.Visibility, or(strings.Join(t.Subscribers, ","), "-"), t.Description)
	}
	tw.Flush()
	return 0
}
