package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

const auditQueryUsage = `usage: kigumi audit query|tail|export [flags]

Reads the audit trail the audit plugin keeps (its Audit page), as you:
with audit.event.read every event, else only what you did yourself.

  query    the events the filters pick, newest first (--limit, 50)
  tail     events as they are stored, oldest first, until interrupted
  export   the events the filters pick as JSON lines as core wrote
           them (--format csv for CSV, --format ocsf for OCSF events),
           recorded in the trail; anyone
           may export what they did themselves (--mine, and all there is
           without audit.export.create). With --bundle, a tar.gz of every
           event from --from (or --since) to --to with the public keys,
           which kigumi audit verify --key <key> audit/<instance> checks;
           needs audit.export.create

Filters: --type (repeatable; core.session.* for a prefix), --activity
(such as delete), --actor, --group, --outcome, --severity, --resource,
--owner (the resource's owner then), --plugin, --trace, --request,
--correlation (every event of one action, such as a run), --entity
(events about it, by it or by its members), --instance, --since (such
as 24h), --from and --to (RFC 3339).

--json prints each event as core wrote it, one per line, for jq.

` + connectNote

// auditFilters are the filters query, tail and export take.
type auditFilters struct {
	types                                                         multiFlag
	actor, group, outcome, severity, resource, plugin, trace, req string
	entity, instance, since, from, to                             string
	activity, owner, correlation                                  string
}

func (a *auditFilters) declare(fs *flag.FlagSet) {
	fs.Var(&a.types, "type", "an event `type`, or a prefix ending in *; repeatable")
	fs.StringVar(&a.actor, "actor", "", "who did it, such as user:default/alice")
	fs.StringVar(&a.group, "group", "", "done by a member of this group, such as group:default/dev")
	fs.StringVar(&a.activity, "activity", "", "create, read, update, delete, execute, logon, logoff or other")
	fs.StringVar(&a.outcome, "outcome", "", "success, failure, denied or unknown")
	fs.StringVar(&a.severity, "severity", "", "info, low, medium, high or critical")
	fs.StringVar(&a.resource, "resource", "", "what it was done to: kind:namespace/name, else its id")
	fs.StringVar(&a.owner, "owner", "", "the resource's owner when it was done, such as group:default/platform")
	fs.StringVar(&a.correlation, "correlation", "", "the action's correlation id, such as a run's id")
	fs.StringVar(&a.plugin, "plugin", "", "the plugin the actor acted through")
	fs.StringVar(&a.trace, "trace", "", "the request's trace id")
	fs.StringVar(&a.req, "request", "", "the request id")
	fs.StringVar(&a.entity, "entity", "", "a catalog entity, kind:namespace/name: events about it, by it or by its members")
	fs.StringVar(&a.instance, "instance", "", "the core instance that wrote it")
	fs.StringVar(&a.since, "since", "", "how far back, such as 24h")
	fs.StringVar(&a.from, "from", "", "from this time, RFC 3339")
	fs.StringVar(&a.to, "to", "", "before this time, RFC 3339")
}

func (a *auditFilters) values() url.Values {
	q := url.Values{}
	if len(a.types) > 0 {
		q.Set("type", strings.Join(a.types, ","))
	}
	for k, v := range map[string]string{"actor": a.actor, "group": a.group, "outcome": a.outcome, "severity": a.severity,
		"resource": a.resource, "plugin": a.plugin, "trace": a.trace, "request": a.req, "entity": a.entity,
		"instance": a.instance, "since": a.since, "from": a.from, "to": a.to,
		"activity": a.activity, "owner": a.owner, "correlation": a.correlation} {
		if v != "" {
			q.Set(k, v)
		}
	}
	return q
}

// auditItem is an event as the audit plugin answers it.
type auditItem struct {
	Instance string          `json:"instance"`
	Seq      uint64          `json:"seq"`
	Event    json.RawMessage `json:"event"`
	Chain    struct {
		OK      bool   `json:"ok"`
		Problem string `json:"problem"`
		Signed  bool   `json:"signed"`
	} `json:"chain"`
}

type auditPage struct {
	Scope string      `json:"scope"`
	Items []auditItem `json:"items"`
	Next  string      `json:"next"`
	Last  int64       `json:"last"`
}

// auditClient calls the audit plugin's API through core.
type auditClient struct {
	base, token, mount string
	// core calls core's own API, /_kigumi/audit, rather than the plugin's.
	core bool
}

func (c auditClient) url(path string, q url.Values) string {
	u := c.base + "/api" + strings.TrimRight(c.mount, "/") + path
	if c.core {
		u = c.base + "/_kigumi/audit" + path
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

func (c auditClient) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, q, nil, out)
}

// do calls the plugin's API with in, if not nil, as the JSON body.
func (c auditClient) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.url(path, q), body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Accept", "application/json")
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	err = doJSON(r, out)
	var api *apiError
	if errors.As(err, &api) && api.Status == http.StatusNotFound && api.Code == "" && !c.core {
		return fmt.Errorf("%w (is the audit plugin installed, mounted at %s? set --mount)", err, c.mount)
	}
	if errors.As(err, &api) && api.Status == http.StatusUnauthorized {
		return fmt.Errorf("%w (sign in with %s, or set KIGUMI_API_TOKEN to an API token)", err, signInHint(c.base))
	}
	return err
}

// auditSetup parses the flags common to the subcommands and connects.
func auditSetup(name string, args []string, extra func(*flag.FlagSet), stdout, stderr io.Writer) (auditClient, *auditFilters, bool, int, bool) {
	fs := flag.NewFlagSet("audit "+name, flag.ContinueOnError)
	server := serverFlag(fs)
	mount := fs.String("mount", "/audit", "where the audit plugin is mounted")
	jsonOut := fs.Bool("json", false, "print each event as core wrote it, one per line")
	f := &auditFilters{}
	f.declare(fs)
	if extra != nil {
		extra(fs)
	}
	if code, ok := parse(fs, args, auditQueryUsage+"\nflags:\n", stdout, stderr); !ok {
		return auditClient{}, nil, false, code, false
	}
	if fs.NArg() > 0 || !strings.HasPrefix(*mount, "/") {
		fmt.Fprint(stderr, auditQueryUsage)
		return auditClient{}, nil, false, 2, false
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return auditClient{}, nil, false, 1, false
	}
	return auditClient{base: base, token: token, mount: *mount}, f, *jsonOut, 0, true
}

func auditQuery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	limit := 50
	c, f, jsonOut, code, ok := auditSetup("query", args, func(fs *flag.FlagSet) {
		fs.IntVar(&limit, "limit", limit, "at most this many events")
	}, stdout, stderr)
	if !ok {
		return code
	}
	if limit < 1 {
		fmt.Fprintln(stderr, "error: --limit is at least 1")
		return 2
	}
	q := f.values()
	out := newAuditPrinter(stdout, jsonOut)
	defer out.flush()
	for left := limit; left > 0; {
		q.Set("limit", fmt.Sprint(min(left, 500)))
		var p auditPage
		if err := c.get(ctx, "/events", q, &p); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if p.Scope == "own" && left == limit {
			fmt.Fprintln(stderr, "note: only the events you did yourself: reading others' needs audit.event.read")
		}
		for _, it := range p.Items {
			out.print(it)
		}
		left -= len(p.Items)
		if p.Next == "" {
			break
		}
		q.Set("before", p.Next)
	}
	return 0
}

// auditTailEvery is how often tail asks for what is new.
var auditTailEvery = 2 * time.Second

func auditTail(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	every := auditTailEvery
	c, f, jsonOut, code, ok := auditSetup("tail", args, func(fs *flag.FlagSet) {
		fs.DurationVar(&every, "every", every, "how often to ask for new events")
	}, stdout, stderr)
	if !ok {
		return code
	}
	q := f.values()
	q.Set("limit", "1")
	var p auditPage
	if err := c.get(ctx, "/events", q, &p); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if p.Scope == "own" {
		fmt.Fprintln(stderr, "note: only the events you did yourself: reading others' needs audit.event.read")
	}
	out := newAuditPrinter(stdout, jsonOut)
	q.Set("limit", "500")
	last := p.Last
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(every):
		}
		q.Set("after", fmt.Sprint(last))
		for {
			var p auditPage
			err := c.get(ctx, "/events", q, &p)
			var api *apiError
			if ctx.Err() != nil {
				return 0
			}
			if errors.As(err, &api) && (api.Status == http.StatusUnauthorized || api.Status == http.StatusForbidden || api.Status == http.StatusBadRequest) {
				fmt.Fprintln(stderr, "error:", err)
				return 1
			}
			if err != nil {
				// Down for a moment, as while core restarts: ask again.
				fmt.Fprintln(stderr, "warning:", err)
				break
			}
			for _, it := range p.Items {
				out.print(it)
			}
			out.flush()
			last = p.Last
			q.Set("after", fmt.Sprint(last))
			if len(p.Items) < 500 {
				break
			}
		}
	}
}

func auditExport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var format, output string
	var bundle, mine bool
	c, f, _, code, ok := auditSetup("export", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&mine, "mine", false, "only what you did yourself (GDPR's right of access)")
		fs.StringVar(&format, "format", "jsonl", "jsonl (as core wrote them), ocsf (OCSF events, for SIEMs) or csv")
		fs.BoolVar(&bundle, "bundle", false, "a tar.gz for auditors: every event from --from (or --since) to --to, signed, with the keys")
		fs.StringVar(&output, "o", "", "write to `FILE`, not stdout")
	}, stdout, stderr)
	if !ok {
		return code
	}
	q := f.values()
	path := "/export"
	if bundle && mine {
		fmt.Fprintln(stderr, "error: --bundle holds every event of a time range: --mine does not go with it")
		return 2
	}
	if mine {
		q.Set("mine", "true")
	}
	if bundle {
		path = "/bundle"
		for k := range q {
			if k != "since" && k != "from" && k != "to" {
				fmt.Fprintf(stderr, "error: --bundle holds every event of a time range: --%s does not go with it\n", k)
				return 2
			}
		}
		if output == "" {
			fmt.Fprintln(stderr, "error: --bundle needs -o FILE")
			return 2
		}
	} else {
		q.Set("format", format)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(path, q), nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("User-Agent", userAgent())
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "error:", responseError(resp, c.base))
		return 1
	}
	if output == "" {
		if _, err := io.Copy(stdout, resp.Body); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		return 0
	}
	// A file only when the whole export came: never half of one.
	tmp, err := os.CreateTemp(filepath.Dir(output), "."+filepath.Base(output)+".*")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, resp.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), output)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stderr, "wrote %s\n", output)
	return 0
}

// auditPrinter prints events as a table, or as JSON lines.
type auditPrinter struct {
	json bool
	w    io.Writer
	tw   *tabwriter.Writer
	head bool
}

func newAuditPrinter(w io.Writer, asJSON bool) *auditPrinter {
	return &auditPrinter{json: asJSON, w: w, tw: tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)}
}

func (p *auditPrinter) print(it auditItem) {
	if p.json {
		fmt.Fprintf(p.w, "%s\n", it.Event)
		return
	}
	var e specaudit.Event
	_ = json.Unmarshal(it.Event, &e)
	if !p.head {
		fmt.Fprintln(p.tw, "TIME\tTYPE\tOUTCOME\tACTOR\tRESOURCE\tCHAIN")
		p.head = true
	}
	chain := "not signed yet"
	switch {
	case !it.Chain.OK:
		chain = "broken: " + it.Chain.Problem
	case it.Chain.Signed:
		chain = "signed"
	}
	actor := e.Actor.Sub
	if actor == "" {
		actor = e.Actor.Type
	}
	fmt.Fprintf(p.tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Time.Local().Format(time.DateTime), e.Type, e.Outcome, oneLine(actor), oneLine(auditResource(e.Resource)), oneLine(chain))
}

func (p *auditPrinter) flush() { p.tw.Flush() }

// auditResource names what an event is about as the plugin does: an
// entity as kind:namespace/name, else its id.
func auditResource(r *specaudit.Resource) string {
	switch {
	case r == nil:
		return "-"
	case r.Kind != "" && r.Name != "":
		ns := r.Namespace
		if ns == "" {
			ns = "default"
		}
		return strings.ToLower(r.Kind) + ":" + ns + "/" + r.Name
	case r.ID != "":
		return r.ID
	case r.Name != "":
		return r.Type + " " + r.Name
	}
	return r.Type
}

// oneLine keeps a cell to one line: what events hold was typed by people.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}
