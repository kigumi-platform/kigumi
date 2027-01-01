package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const completionUsage = `usage: kigumi completion bash|zsh|fish|powershell

Prints the script that completes kigumi's commands, flags and values when
you press Tab. Load it from your shell's own file:

  bash        echo 'source <(kigumi completion bash)' >> ~/.bashrc
  zsh         echo 'source <(kigumi completion zsh)' >> ~/.zshrc
  fish        kigumi completion fish > ~/.config/fish/completions/kigumi.fish
  powershell  Add-Content $PROFILE 'kigumi completion powershell | Out-String | Invoke-Expression'

In zsh, the line has to come after the one that runs compinit. PowerShell
is version 7 or later.

Names of plugins and entities come from the kigumi you are signed in to,
and are those you may see. When it doesn't answer within 2 seconds, Tab
completes the rest.
`

//go:embed completion
var completionScripts embed.FS

var shells = []string{"bash", "zsh", "fish", "powershell"}

func completionCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("completion", flag.ContinueOnError)
	if code, ok := parse(fs, args, completionUsage, stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 || !slices.Contains(shells, fs.Arg(0)) {
		fmt.Fprint(stderr, completionUsage)
		return 2
	}
	b, err := completionScripts.ReadFile("completion/kigumi." + fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	stdout.Write(b)
	return 0
}

// completeCommand is what the scripts call, with the words of the line after
// kigumi. The last is the one being typed, with a + before it, as some
// shells drop an empty argument. It answers a value a line, each with a tab
// and what it is, and last what else the shell does:
//
//	:none   nothing
//	:more   no space after the value, which goes on
//	:files  complete files, or :dirs, folders
const completeCommand = "__complete"

// completeWithin is how long a Tab may wait for a running kigumi.
const completeWithin = 2 * time.Second

// choice is a value to complete with, and what it is.
type choice struct{ value, about string }

// values is what an argument or a flag can be.
type values struct {
	then string // the last line of the answer, "none" when empty
	of   func(ctx context.Context, l *line) []choice
}

// line is what was typed before the word being completed.
type line struct {
	flags map[string]string // the last value of each, by its long name
	args  []string
	word  string // the value so far
}

func complete(args []string, stdout io.Writer) int {
	if len(args) == 0 || !strings.HasPrefix(args[len(args)-1], "+") {
		return 2
	}
	ctx, stop := context.WithTimeout(context.Background(), completeWithin)
	defer stop()
	found, then := suggest(ctx, args[:len(args)-1], args[len(args)-1][1:])
	for _, c := range found {
		fmt.Fprintf(stdout, "%s\t%s\n", c.value, plain(c.about))
	}
	fmt.Fprintln(stdout, ":"+cmpOr(then, "none"))
	return 0
}

// suggest is what word can become after words, and what the shell does.
func suggest(ctx context.Context, words []string, word string) ([]choice, string) {
	help := len(words) > 0 && words[0] == "help"
	if help {
		words = words[1:]
	}
	words = unalias(words)
	c, rest := findCommand(words)
	if c == nil {
		return nextNames(words, word, help), ""
	}
	if help {
		return nil, ""
	}
	fs := c.flags()
	l := &line{flags: map[string]string{}, word: word}
	var waits *flag.Flag // for the word, its value
	ended := false       // by --, after which nothing is a flag
	for _, w := range rest {
		switch {
		case waits != nil:
			l.flags[longName(waits.Name)] = w
			waits = nil
		case !ended && w == "--":
			ended = true
		case !ended && len(w) > 1 && w[0] == '-':
			name, value, given := strings.Cut(strings.TrimLeft(w, "-"), "=")
			if f := fs.Lookup(name); f != nil && !given && !isBool(f) {
				waits = f
			} else {
				l.flags[longName(name)] = value
			}
		default:
			l.args = append(l.args, w)
			if c.name == "plugin exec" {
				ended = true // the rest is the plugin's program's
			}
		}
	}
	if waits != nil {
		return valuesOf(c, waits).suggest(ctx, l, "")
	}
	if !ended && strings.HasPrefix(word, "-") {
		name, value, given := strings.Cut(strings.TrimLeft(word, "-"), "=")
		if !given {
			return l.flagChoices(fs), ""
		}
		f := fs.Lookup(name)
		if f == nil {
			return nil, ""
		}
		l.word = value
		return valuesOf(c, f).suggest(ctx, l, word[:len(word)-len(value)])
	}
	i := len(l.args)
	if c.rest {
		i = min(i, len(c.args)-1)
	}
	if i < len(c.args) {
		return c.args[i].suggest(ctx, l, "")
	}
	if word == "" && !ended {
		return l.flagChoices(fs), ""
	}
	return nil, ""
}

// nextNames is what can follow the names in words. Other names of commands
// are offered only when nothing else fits: they are for typing less.
func nextNames(words []string, word string, help bool) []choice {
	var out []choice
	seen := map[string]bool{}
	add := func(name, about string) {
		if strings.HasPrefix(name, word) && !seen[name] {
			seen[name] = true
			out = append(out, choice{name, about})
		}
	}
	about := groupAbout
	for _, c := range commands() {
		names := strings.Fields(c.name)
		if len(names) <= len(words) || !slices.Equal(names[:len(words)], words) {
			continue
		}
		next := names[len(words)]
		if len(names) == len(words)+1 {
			add(next, c.does)
		} else {
			add(next, about[strings.Join(names[:len(words)+1], " ")])
		}
	}
	if len(words) > 0 || help {
		return out
	}
	add("help", "show a command's flags")
	if strings.HasPrefix(word, "-") {
		add("--help", "show every command")
	}
	if len(out) == 0 {
		for _, a := range slices.Sorted(maps.Keys(aliases)) {
			add(a, "short for "+aliases[a])
		}
	}
	return out
}

// groupAbout is what the names are about that have commands under them.
var groupAbout = map[string]string{
	"audit":             "check, search and export the audit trail",
	"audit hold":        "legal holds",
	"audit restriction": "people whose events are restricted",
	"auth":              "sign in and out",
	"catalog":           "check catalog files",
	"config":            "the config kigumi runs with",
	"db":                "plugins' records",
	"end-of-life":       "how long software is supported",
	"event":             "events of a running kigumi",
	"plugin":            "plugins of a running kigumi, and new ones",
	"security":          "security problems, and what to fix first",
	"scorecard":         "how entities do on their scorecards",
	"workflow":          "workflows and their runs",
	"workflow run":      "decide on a run that waits",
}

// flagCatcher is a stdout that has parse hand over a command's flags instead
// of running it.
type flagCatcher struct {
	io.Writer
	flags *flag.FlagSet
}

// flags are the command's own, so there is no other list of them. The
// command is only asked for its help, which never runs it.
func (c *command) flags() *flag.FlagSet {
	got := &flagCatcher{Writer: io.Discard}
	c.run([]string{"--help"}, got, io.Discard)
	if got.flags == nil {
		return flag.NewFlagSet(c.name, flag.ContinueOnError)
	}
	return got.flags
}

func isBool(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// longName is a flag's long name: -c is short for --config.
func longName(name string) string {
	if name == "c" {
		return "config"
	}
	return name
}

// flagChoices are the flags of fs that l.word can become, without those that
// are given and count once.
func (l *line) flagChoices(fs *flag.FlagSet) []choice {
	var out []choice
	add := func(name, about string) {
		if strings.HasPrefix(name, l.word) {
			out = append(out, choice{name, about})
		}
	}
	fs.VisitAll(func(f *flag.Flag) {
		_, given := l.flags[longName(f.Name)]
		// The kinds of flag that can be given again are this program's own.
		if _, once := f.Value.(flag.Getter); given && once {
			return
		}
		_, about := flag.UnquoteUsage(f)
		switch {
		case len(f.Name) == 1:
			add("-"+f.Name, about)
		case isBool(f) && f.DefValue == "true":
			add("--"+f.Name+"=false", "don't "+about)
		default:
			add("--"+f.Name, about)
		}
	})
	add("--help", "show help")
	return out
}

// safeValue is what a value from a kigumi can be: nothing a shell would do
// something with, or take for a flag.
var safeValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@~+,-]*$`)

// suggest are the values l.word can become, each with before in front.
func (v values) suggest(ctx context.Context, l *line, before string) ([]choice, string) {
	if v.of == nil {
		return nil, v.then
	}
	var out []choice
	seen := map[string]bool{}
	for _, c := range v.of(ctx, l) {
		if strings.HasPrefix(c.value, l.word) && safeValue.MatchString(c.value) && !seen[c.value] {
			seen[c.value] = true
			out = append(out, choice{before + c.value, c.about})
		}
	}
	return out, v.then
}

// ---- what values can be ----

var (
	free    = values{} // anything: there is nothing to offer
	files   = values{then: "files"}
	folders = values{then: "dirs"}

	shellNames = oneOf(shells...)
	kinds      = values{of: func(context.Context, *line) []choice {
		var out []choice
		for _, k := range catalogspec.Kinds {
			out = append(out, choice{k, ""})
		}
		return out
	}}
)

// oneOf is one of some words.
func oneOf(words ...string) values {
	return values{of: func(context.Context, *line) []choice {
		var out []choice
		for _, w := range words {
			out = append(out, choice{w, ""})
		}
		return out
	}}
}

// flagValues is what the value of each flag that takes one can be. A flag
// that means something else for one command has its name before it. A test
// fails when a flag is missing.
var flagValues = map[string]values{
	"config": files, "c": files, "o": files, "key": files, "token-file": files, "paths-from": files, "secrets-file": files,
	"admin-url-file": files, "path": files, "extra-kind-schemas": files, "catalog": folders, "dir": folders,

	"server": servers, "log-level": oneOf(config.LogDebug, config.LogInfo, config.LogWarn, config.LogError), "kind": kinds,
	"plugin": runningPlugins, "source": runningPlugins, "scope": scopes, "event watch --type": eventTypeNames,

	"actor": refs("user", "serviceaccount"), "group": refs("group"), "resource": refs(), "entity": refs(), "subject": refs(),
	"service-account": refs("serviceaccount"), "owner": entities("group", "user"), "within": entities("system", "domain"),
	"environment": entities("environment"), "scorecard": entities("scorecard"),
	"audit query --owner": refs("group", "user"), "audit tail --owner": refs("group", "user"), "audit export --owner": refs("group", "user"),

	"activity": oneOf("create", "read", "update", "delete", "execute", "logon", "logoff", "other"),
	"outcome":  oneOf("success", "failure", "denied", "unknown"), "severity": oneOf("info", "low", "medium", "high", "critical"),
	"format": oneOf("jsonl", "csv", "ocsf"), "color": oneOf(colorModes...), "on-error": oneOf("allow", "deny"), "trigger": oneOf("schedule", "api", "manual", "retry", "rerun", "other"), "db copy --to": oneOf("postgres", "sqlite"),
	"end-of-life list --state": worded(supportWords), "security list --state": worded(urgencyWords), "level": oneOf(urgencyLevels...), "among": worded(amongWords),

	"audience": free, "base": free, "check": free, "correlation": free, "cutoff": free, "days": free, "from": free, "head": free,
	"input": free, "instance": free, "label": free, "lifetime": free, "limit": free, "module": free, "mount": free, "permission": free,
	"reason": free, "remote": free, "repository": free, "request": free, "resource-version": free, "review-by": free, "run": free,
	"since": free, "every": free, "software": free, "step": free, "timeout": free, "to": free, "token-env": free, "trace": free, "type": free,
}

// worded are the keys of words, with what each means.
func worded(words map[string]string) values {
	return values{of: func(context.Context, *line) []choice {
		var out []choice
		for _, s := range slices.Sorted(maps.Keys(words)) {
			out = append(out, choice{s, words[s]})
		}
		return out
	}}
}

func valuesOf(c *command, f *flag.Flag) values {
	if isBool(f) {
		return oneOf("true", "false")
	}
	if v, ok := flagValues[c.name+" --"+f.Name]; ok {
		return v
	}
	return flagValues[f.Name]
}

// servers are those there is a login for.
var servers = values{of: func(context.Context, *line) []choice {
	c, err := loadCredentials()
	if err != nil {
		return nil
	}
	var out []choice
	for _, u := range slices.Sorted(maps.Keys(c.Servers)) {
		out = append(out, choice{u, "signed in as " + c.Servers[u].User.who()})
	}
	return out
}}

// configPlugins are the plugins of the config file, for commands that run on
// core's machine.
var configPlugins = values{of: func(_ context.Context, l *line) []choice {
	cfg, err := config.Load(cmpOr(l.flags["config"], defaultConfig))
	if err != nil {
		return nil
	}
	var out []choice
	for _, p := range cfg.Plugins {
		if !slices.Contains(l.args, p.Name) {
			out = append(out, choice{p.Name, ""})
		}
	}
	return out
}}

// runningPlugins are the plugins of the kigumi the command would call.
var runningPlugins = values{of: func(ctx context.Context, l *line) []choice {
	base, err := localServer(l.flags["server"], "")
	if err != nil {
		return nil
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_kigumi/plugins", nil)
	if err != nil {
		return nil
	}
	var got []struct{ Name, Status string }
	if doJSON(r, &got) != nil {
		return nil
	}
	var out []choice
	for _, p := range got {
		out = append(out, choice{p.Name, p.Status})
	}
	return out
}}

var scopes = values{of: func(ctx context.Context, l *line) []choice {
	out := []choice{{"core:read", "read core's own API"}, {"core:write", "change things through core's own API"}}
	for _, p := range runningPlugins.of(ctx, l) {
		out = append(out, choice{p.value + ":read", "read through " + p.value}, choice{p.value + ":write", "change things through " + p.value})
	}
	return out
}}

// get asks the kigumi the command would call. A token of the environment
// only goes to the kigumi the environment or a login names: a --server on
// the line isn't sent one before Enter is pressed, unless it gave it.
func (l *line) get(ctx context.Context, path string, q url.Values, out any) error {
	var base, token string
	var err error
	if s := l.flags["server"]; s != "" {
		if base, err = normalizeServer(s); err == nil {
			token, err = storedToken(base, io.Discard)
		}
	} else {
		base, token, err = connect("", io.Discard)
	}
	if err != nil {
		return err
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return getJSON(ctx, base+path, token, out)
}

var eventTypeNames = values{of: func(ctx context.Context, l *line) []choice {
	var got struct {
		Items []struct{ Type, Description string }
	}
	if l.get(ctx, "/_kigumi/event-types", nil, &got) != nil {
		return nil
	}
	var out []choice
	for _, t := range got.Items {
		out = append(out, choice{t.Type, t.Description})
	}
	return out
}}

// mount is where the workflows plugin is, for the command.
func (l *line) mount() string { return cmpOr(l.flags["mount"], "/workflows") }

var workflowRefs = values{of: func(ctx context.Context, l *line) []choice {
	var out []choice
	for _, e := range l.entities(ctx, "workflow", l.word) {
		out = append(out, choice{e.namespace + "/" + e.name, e.title})
	}
	return out
}}

// waitingRuns are the runs of the line's Workflow that wait for approval.
var waitingRuns = values{of: func(ctx context.Context, l *line) []choice {
	var got struct{ Items []cliRun }
	q := url.Values{"entity": {"workflow:" + l.args[0]}, "status": {"waiting"}, "limit": {"100"}}
	if !workflowRefRE.MatchString(l.args[0]) || l.get(ctx, runsAPI("", l.mount()), q, &got) != nil {
		return nil
	}
	var out []choice
	for _, r := range got.Items {
		about := ""
		if len(r.Waits) > 0 {
			about = cmpOr(r.Waits[0].Title, r.Waits[0].Step)
		}
		out = append(out, choice{r.Engine + "/" + r.ID, about})
	}
	return out
}}

// waitingPullRequests are those from forks that wait for approval.
var waitingPullRequests = values{of: func(ctx context.Context, l *line) []choice {
	var got struct {
		Items []struct{ ID, Title string }
	}
	if !workflowRefRE.MatchString(l.args[0]) || l.get(ctx, workflowAPI("", l.mount(), l.args[0])+"/triggers/approvals", nil, &got) != nil {
		return nil
	}
	var out []choice
	for _, a := range got.Items {
		out = append(out, choice{a.ID, a.Title})
	}
	return out
}}

type listedEntity struct{ kind, namespace, name, title string }

func (e listedEntity) ref() string { return e.kind + ":" + e.namespace + "/" + e.name }

// entities are the catalog's of a kind that typed, a name or namespace/name,
// can become.
func (l *line) entities(ctx context.Context, kind, typed string) []listedEntity {
	q := url.Values{"kind": {kind}, "limit": {"100"}}
	if ns, name, ok := strings.Cut(typed, "/"); ok {
		q.Set("namespace", ns)
		typed = name
	} else if kind == "workflow" {
		typed = "" // it can be a namespace
	}
	if typed != "" {
		q.Set("q", typed) // names that start with it are first
	}
	var got struct {
		Items []struct {
			Metadata struct{ Namespace, Name, Title string }
		}
	}
	if l.get(ctx, "/api/_cap/catalog.v1/entities", q, &got) != nil {
		return nil
	}
	var out []listedEntity
	for _, i := range got.Items {
		out = append(out, listedEntity{kind, cmpOr(i.Metadata.Namespace, "default"), i.Metadata.Name, i.Metadata.Title})
	}
	return out
}

// entities is an entity of one of kinds. The first is the one meant without
// a kind, so checkout is component:default/checkout.
func entities(kinds ...string) values { return entityValues(true, kinds) }

// refs is an entity of one of kinds, or of any without them, in full.
func refs(kinds ...string) values { return entityValues(false, kinds) }

func entityValues(short bool, kinds []string) values {
	return values{of: func(ctx context.Context, l *line) []choice {
		kind, rest, full := strings.Cut(l.word, ":")
		ask := kinds
		switch {
		case full && (len(kinds) == 0 || slices.Contains(kinds, kind)):
			ask = []string{kind}
		case full:
			return nil
		case len(kinds) == 0:
			return nil // of every kind would be too much
		default:
			rest = ""
			if short {
				rest = l.word
			}
		}
		found := make([][]listedEntity, len(ask))
		var wg sync.WaitGroup
		for i, k := range ask {
			wg.Go(func() { found[i] = l.entities(ctx, k, rest) })
		}
		wg.Wait()
		var out []choice
		for _, e := range slices.Concat(found...) {
			value := e.ref()
			if short && !full && e.kind == kinds[0] {
				if value = e.namespace + "/" + e.name; e.namespace == "default" && !strings.Contains(l.word, "/") {
					value = e.name
				}
			}
			out = append(out, choice{value, e.title})
		}
		return out
	}}
}
