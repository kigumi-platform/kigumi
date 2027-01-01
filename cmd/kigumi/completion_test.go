package main

import (
	"bytes"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// tab is what pressing Tab gives: the values, and what else the shell does.
func tab(t *testing.T, line string) (found []string, then string) {
	t.Helper()
	words := strings.Split(line, " ")
	words[len(words)-1] = "+" + words[len(words)-1]
	var out, errs bytes.Buffer
	if code := run(append([]string{completeCommand}, words...), &out, &errs); code != 0 || errs.Len() > 0 {
		t.Fatalf("%q: exit %d, %s", line, code, errs.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	for _, l := range lines[:len(lines)-1] {
		value, _, _ := strings.Cut(l, "\t")
		found = append(found, value)
	}
	return found, lines[len(lines)-1]
}

// alone is a machine with no login and no kigumi.
func alone(t *testing.T) {
	t.Setenv("KIGUMI_CONFIG_DIR", t.TempDir())
	for _, v := range []string{"KIGUMI_SERVER", "KIGUMI_API_TOKEN", "KIGUMI_API_TOKEN_FILE"} {
		t.Setenv(v, "")
	}
}

// TestCommands: the list has what running, help and completion need, and
// every command hands its flags over rather than run.
func TestCommands(t *testing.T) {
	alone(t)
	used := map[string]bool{}
	for _, c := range commands() {
		if c.does == "" || c.run == nil || c.rest && len(c.args) == 0 {
			t.Errorf("%s: say what it does, how it runs and what its arguments are", c.name)
		}
		got := &flagCatcher{Writer: &bytes.Buffer{}}
		if code := c.run([]string{"--help"}, got, &bytes.Buffer{}); code != 0 || got.flags == nil {
			t.Errorf("%s doesn't read its flags with parse: exit %d", c.name, code)
			continue
		}
		if got.flags.Name() != c.name {
			t.Errorf("the flags of %s are called %q", c.name, got.flags.Name())
		}
		got.flags.VisitAll(func(f *flag.Flag) {
			_, own := flagValues[c.name+" --"+f.Name]
			_, shared := flagValues[f.Name]
			used[c.name+" --"+f.Name] = true
			used[f.Name] = used[f.Name] || !own
			if !isBool(f) && !own && !shared {
				t.Errorf("kigumi %s --%s: say in flagValues what it can be, free when anything", c.name, f.Name)
			}
		})
		names := strings.Fields(c.name)
		for n := 1; n < len(names); n++ {
			group := strings.Join(names[:n], " ")
			if groups()[group] == "" || groupAbout[group] == "" {
				t.Errorf("%s has commands under it: give it a help in groups and a line in groupAbout", group)
			}
		}
	}
	for f := range flagValues {
		if !used[f] {
			t.Errorf("flagValues has %s, which no command takes", f)
		}
	}
}

func TestComplete(t *testing.T) {
	alone(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "k.yml")
	if err := os.WriteFile(conf, []byte("apiVersion: kigumi/v1\nplugins:\n  - {name: catalog, url: http://127.0.0.1:1, token: a-token-for-a-test}\n  - {name: auth-basic, url: http://127.0.0.1:2, token: a-token-for-a-test}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		line, want, then string
	}{
		{"pl", "plugin", ":none"},
		{"eo", "eol", ":none"}, // no command begins with it
		{"wf", "wf", ":none"},
		{"plugin re", "restart", ":none"},
		{"plugins re", "restart", ":none"},
		{"audit ho", "hold", ":none"},
		{"audit hold ", "list create release", ":none"},
		{"help sc", "schema scorecard", ":none"},
		{"help version ", "", ":none"},
		{"nothing ", "", ":none"},
		{"eol list --st", "--state", ":none"},
		{"eol list --state en", "ended endingSoon", ":none"},
		{"eol list --state=en", "--state=ended --state=endingSoon", ":none"},
		{"security list --state fix", "fixNow fixSoon", ":none"},
		{"security problem x --among a", "accepted affected", ":none"},
		{"eol list --state ended --st", "", ":none"},
		{"event watch --type a.v1 --ty", "--type", ":none"}, // it can be given again
		{"plugin restart x --wa", "--wait=false", ":none"},
		{"version ", "--color --help", ":none"},
		{"validate -c ", "", ":files"},
		{"validate --config=k", "", ":files"},
		{"catalog validate ", "", ":files"},
		{"catalog validate a.yaml --stri", "--strict", ":none"},
		{"catalog validate -- --stri", "", ":files"},
		{"catalog schema --kind Comp", "Component", ":none"},
		{"plugin new --dir ", "", ":dirs"},
		{"run --log-level ", "debug info warn error", ":none"},
		{"completion ", "bash zsh fish powershell", ":none"},
		{"db status -c " + conf + " ", "catalog auth-basic", ":none"},
		{"db status --config=" + conf + " catalog ", "auth-basic", ":none"},
		{"plugin exec -c " + conf + " a", "auth-basic", ":none"},
		{"plugin exec -c " + conf + " auth-basic --c", "", ":files"}, // the program's own
		{"plugin new x y", "", ":none"},
	} {
		found, then := tab(t, c.line)
		if strings.Join(found, " ") != c.want || then != c.then {
			t.Errorf("%q: %q %s, want %q %s", c.line, found, then, c.want, c.then)
		}
	}
	// Every flag of a command is there, and help.
	if found, _ := tab(t, "status -"); !slices.Contains(found, "--json") || !slices.Contains(found, "--server") || !slices.Contains(found, "--help") {
		t.Errorf("status: %q", found)
	}
}

// Names come from the kigumi in use, and only what a shell can take.
func TestCompleteFromServer(t *testing.T) {
	alone(t)
	var token string
	var mu sync.Mutex // names of several kinds are asked for at once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			mu.Lock()
			token = a
			mu.Unlock()
		}
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/_kigumi/plugins":
			w.Write([]byte(`[{"name":"catalog","status":"ready"},{"name":"auth-basic","status":"ready"},{"name":"c$(id)","status":"ready"},{"name":"-c","status":"x"}]`))
		case r.URL.Path == "/_kigumi/event-types":
			w.Write([]byte(`{"items":[{"type":"catalog.entity.changed.v1","description":"a\tb\u001b[2J"}]}`))
		case r.URL.Path == "/api/_cap/catalog.v1/entities" && q.Get("kind") == "component" && (q.Get("namespace") == "" || q.Get("namespace") == "default" && q.Get("q") == "ch"):
			w.Write([]byte(`{"items":[{"metadata":{"name":"checkout","title":"Checkout"}},{"metadata":{"name":"chat","namespace":"shop"}},{"metadata":{"name":"cart"}}]}`))
		case r.URL.Path == "/api/_cap/catalog.v1/entities" && q.Get("kind") == "component" && q.Get("namespace") == "shop" && q.Get("q") == "ch":
			w.Write([]byte(`{"items":[{"metadata":{"name":"chat","namespace":"shop"}}]}`))
		case r.URL.Path == "/api/_cap/catalog.v1/entities" && q.Get("kind") == "workflow":
			w.Write([]byte(`{"items":[{"metadata":{"name":"deploy","namespace":"default"}}]}`))
		case r.URL.Path == "/api/_cap/catalog.v1/entities" && q.Get("kind") == "group":
			w.Write([]byte(`{"items":[{"metadata":{"name":"dev"}}]}`))
		case r.URL.Path == "/api/_cap/catalog.v1/entities" && q.Get("kind") == "user":
			w.Write([]byte(`{"items":[{"metadata":{"name":"dana"}}]}`))
		case r.URL.Path == "/api/workflows/runs" && q.Get("entity") == "workflow:default/deploy":
			w.Write([]byte(`{"items":[{"engine":"workflow-dagu","id":"deploy~r1","waits":[{"step":"review"}]}]}`))
		case r.URL.Path == "/api/workflows/workflows/default/deploy/triggers/approvals":
			w.Write([]byte(`{"items":[{"id":"0123456789abcdef","title":"Fix it"}]}`))
		default:
			http.Error(w, "{}", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("KIGUMI_SERVER", srv.URL)
	t.Setenv("KIGUMI_API_TOKEN", "from-the-environment")
	for line, want := range map[string]string{
		"plugin restart ":                          "catalog auth-basic",
		"auth login --scope cat":                   "catalog:read catalog:write",
		"event watch --type cat":                   "catalog.entity.changed.v1",
		"sc show ch":                               "checkout",
		"sc show ":                                 "checkout shop/chat cart",
		"sc show shop/ch":                          "shop/chat",
		"sc show component:default/ch":             "component:default/checkout",
		"sc show nothing:default/ch":               "",
		"eol list --owner d":                       "dev",
		"eol list --owner user:":                   "user:default/dana",
		"audit query --group ":                     "group:default/dev",
		"audit query --entity component:":          "component:default/checkout component:shop/chat component:default/cart",
		"workflow waiting d":                       "default/deploy",
		"workflow run approve default/deploy ":     "workflow-dagu/deploy~r1",
		"workflow run approve not-one ":            "",
		"workflow approve default/deploy 0":        "0123456789abcdef",
		"plugin restart --server " + srv.URL + " ": "catalog auth-basic",
	} {
		if found, _ := tab(t, line); strings.Join(found, " ") != want {
			t.Errorf("%q: %q, want %q", line, found, want)
		}
	}
	if token != "Bearer from-the-environment" {
		t.Errorf("sent %q", token)
	}
	// What a kigumi says can't move the cursor or make a line of its own.
	var out bytes.Buffer
	run([]string{completeCommand, "event", "watch", "--type", "+"}, &out, &out)
	if out.String() != "catalog.entity.changed.v1\ta b[2J\n:none\n" {
		t.Errorf("%q", out.String())
	}
	// Tab doesn't send the environment's token to a server on the line.
	token = ""
	tab(t, "sc show --server "+srv.URL+" ")
	if strings.Contains(token, "from-the-environment") {
		t.Error("the environment's token went to --server before Enter")
	}
}

// A kigumi that hangs doesn't hold the prompt.
func TestCompleteInTime(t *testing.T) {
	alone(t)
	free := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-free }))
	defer srv.Close()
	defer close(free)
	t.Setenv("KIGUMI_SERVER", srv.URL)
	start := time.Now()
	if found, then := tab(t, "sc show c"); len(found) > 0 || then != ":none" || time.Since(start) > completeWithin+2*time.Second {
		t.Errorf("%q %s after %s", found, then, time.Since(start))
	}
}

// Flags work before, between and after the other arguments; after -- there
// are none.
func TestFlagsAnywhere(t *testing.T) {
	for _, c := range []struct {
		args []string
		json bool
		rest string
	}{
		{[]string{"--json", "a", "b"}, true, "a b"},
		{[]string{"a", "--json", "b"}, true, "a b"},
		{[]string{"a", "b", "--json"}, true, "a b"},
		{[]string{"a", "--", "--json", "b"}, false, "a --json b"},
		{[]string{"--", "a", "--json"}, false, "a --json"},
		{[]string{"-", "--json"}, true, "-"},
		{nil, false, ""},
	} {
		fs := flag.NewFlagSet("x", flag.ContinueOnError)
		json := fs.Bool("json", false, "")
		var out, errs bytes.Buffer
		if code, ok := parse(fs, c.args, "", &out, &errs); !ok || *json != c.json || strings.Join(fs.Args(), " ") != c.rest {
			t.Errorf("%q: %d %v %v %q", c.args, code, ok, *json, fs.Args())
		}
	}
}

// Each script completes in its shell. One that isn't installed is skipped.
func TestCompletionScripts(t *testing.T) {
	alone(t)
	bin := filepath.Join(t.TempDir(), "kigumi")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "my file.yml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Each prints what Tab gives for the line in LINE, a value a line.
	for shell, script := range map[string][]string{
		"bash": {"bash", "--norc", "-c", `source <(kigumi completion bash)
COMP_LINE=$LINE COMP_POINT=${#LINE}
compopt() { :; }
_kigumi
printf '%s\n' "${COMPREPLY[@]}"`},
		"fish": {"fish", "--no-config", "-c", `kigumi completion fish | source; complete -C "$LINE" | string replace -r '\t.*' ''; true`},
		"powershell": {"pwsh", "-NoProfile", "-Command", `kigumi completion powershell | Out-String | Invoke-Expression
[System.Management.Automation.CommandCompletion]::CompleteInput($env:LINE, $env:LINE.Length, $null).CompletionMatches | ForEach-Object { $_.CompletionText }`},
	} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(script[0]); err != nil {
				t.Skip(script[0] + " isn't installed")
			}
			for line, want := range map[string]string{
				"kigumi pl":                      `^plugin$`,
				"kigumi eol list --state end":    `^ended\nendingSoon$`,
				"kigumi plugin restart x --wait": `--wait|false`,
				"kigumi validate -c my":          `my\\? file\.yml`,
				"kigumi validate --config=my":    `my\\? file\.yml`,
				"kigumi run ":                    `--log-level`,
				"kigumi version nothing":         `^(nothing)?$`, // no files
			} {
				cmd := exec.Command(script[0], script[1:]...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+":"+os.Getenv("PATH"), "LINE="+line, "HOME="+dir, "XDG_CONFIG_HOME="+dir, "XDG_DATA_HOME="+dir)
				out, err := cmd.CombinedOutput()
				got := strings.TrimSpace(strings.ReplaceAll(string(out), "\r", ""))
				if err != nil && got == "" || !regexp.MustCompile(want).MatchString(got) {
					t.Errorf("%q: %v %q, want %s", line, err, got, want)
				}
			}
		})
	}
}
