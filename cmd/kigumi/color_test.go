package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"text/tabwriter"
)

var escapes = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// Without color, a table is what text/tabwriter makes; color changes no
// column.
func TestTable(t *testing.T) {
	rows := [][]string{{"ready", "a", ""}, {"not ready", "", "last"}, {"zażółć", "a longer one", "-"}}
	var want bytes.Buffer
	tw := tabwriter.NewWriter(&want, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  STATE\tNAME\tNOTE")
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
	for _, mode := range colorModes {
		var out bytes.Buffer
		w := &screen{&out, &mode}
		tab := newTable(w)
		tab.head("  STATE\tNAME\tNOTE")
		for _, r := range rows {
			fmt.Fprintln(tab, stateText(w, r[0])+"\t"+strings.Join(r[1:], "\t"))
		}
		tab.Flush()
		if got := escapes.ReplaceAllString(out.String(), ""); got != want.String() {
			t.Errorf("%s:\n%s\nwant\n%s", mode, got, want.String())
		}
		if colored := escapes.MatchString(out.String()); colored != (mode == "always") {
			t.Errorf("%s: %q", mode, out.String())
		}
	}
}

// By itself, color is only for a terminal that shows it.
func TestColors(t *testing.T) {
	file, err := os.Create(t.TempDir() + "/out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	terminal, err := os.OpenFile("/dev/null", os.O_WRONLY, 0) // a character device too
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	for _, c := range []struct {
		mode, noColor, term string
		w                   *os.File
		want                bool
	}{
		{"auto", "", "xterm", terminal, true},
		{"auto", "", "xterm", file, false},
		{"auto", "1", "xterm", terminal, false},
		{"auto", "", "dumb", terminal, false},
		{"always", "1", "dumb", file, true},
		{"never", "", "xterm", terminal, false},
	} {
		t.Setenv("NO_COLOR", c.noColor)
		t.Setenv("TERM", c.term)
		if got := colors(&screen{c.w, &c.mode}); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	if colors(terminal) {
		t.Error("color without a screen")
	}
}

func TestColorFlag(t *testing.T) {
	alone(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"name":"catalog","status":"ready"},{"name":"inbox","status":"unhealthy"}]`))
	}))
	defer srv.Close()
	for _, c := range []struct {
		args string
		want string // in the output
		none bool   // no color at all
	}{
		{"plugin list --color always", "\x1b[32mready\x1b[0m", false},
		{"plugin list --color=always", "\x1b[1mNAME\x1b[0m", false},
		{"plugin list --color always", "\x1b[31munhealthy\x1b[0m", false},
		{"plugin list", "unhealthy", true},
		{"plugin list --color never", "unhealthy", true},
		{"plugin list --color always --json", `"status":"ready"`, true},
		{"scorecard show --color always", "\x1b[31merror:\x1b[0m give one entity", false},
		{"scorecard show", "error: give one entity", true},
		{"plugin exec --color always -c none.yml inbox --server", "\x1b[31merror:\x1b[0m read config", false},
		{"plugin list --color blue", `error: --color is auto, always or never, not "blue"`, true},
	} {
		var out bytes.Buffer
		run(append(strings.Fields(c.args), "--server", srv.URL), &out, &out)
		if !strings.Contains(out.String(), c.want) || c.none && strings.Contains(out.String(), "\x1b") {
			t.Errorf("%s: %q", c.args, out.String())
		}
	}
}

// Every state has a color, or is here because it needs none.
func TestStateTones(t *testing.T) {
	plain := []string{"No end announced", "Not known", "EXEMPT", "NOT FOR IT"}
	var words []string
	for _, w := range supportWords {
		words = append(words, w)
	}
	for _, w := range checkWords {
		words = append(words, w.word)
	}
	for _, w := range words {
		_, ok := stateTones[w]
		if needs := !strings.Contains(strings.Join(plain, "|"), w); ok != needs {
			t.Errorf("%q: in stateTones %v, want %v", w, ok, needs)
		}
	}
}
