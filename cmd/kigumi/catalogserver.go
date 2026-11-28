package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// The limits of catalog.v1 check, checked here first so the answer is
// about the files, not the request.
const (
	maxCheckFiles = 100
	maxCheckBytes = 1 << 20
)

// checkOnServer has the kigumi at server check the files against its live
// catalog (catalog.v1 check) and reports what it answers. With isNew an
// entity the catalog already has is an error.
func checkOnServer(server string, isNew, strict bool, paths []string, stdout, stderr io.Writer) int {
	files, err := yamlFiles(paths)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if len(files) > maxCheckFiles {
		fmt.Fprintf(stderr, "error: %d files; the server checks at most %d at a time\n", len(files), maxCheckFiles)
		return 1
	}
	type file struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	var req struct {
		Files []file `json:"files"`
	}
	size := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		size += len(b)
		req.Files = append(req.Files, file{f, string(b)})
	}
	if size > maxCheckBytes {
		fmt.Fprintln(stderr, "error: the files are larger than 1 MiB together; check fewer at a time")
		return 1
	}
	body, _ := json.Marshal(req)
	raw, err := callServer(http.MethodPost, server, "/check", body, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var out struct {
		Entities []struct {
			Ref, File string
			Line      int
			Existing  *struct {
				Source string
				Line   int
			}
		}
		Problems []struct {
			File, Severity, Message string
			Line                    int
		}
		Defaults *[]defaultsEffect // nil from a kigumi that does not say
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintln(stderr, "error: cannot read the answer:", err)
		return 1
	}
	var found []finding
	for _, p := range out.Problems {
		found = append(found, finding{p.File, p.Line, p.Severity, p.Message})
	}
	for _, e := range out.Entities {
		if e.Existing == nil {
			continue
		}
		where := "the catalog"
		if e.Existing.Source != "" {
			where = fmt.Sprintf("%s:%d", e.Existing.Source, e.Existing.Line)
		}
		if isNew {
			found = append(found, finding{e.File, e.Line, "error", e.Ref + " is taken: already defined in " + where})
		} else {
			found = append(found, finding{e.File, e.Line, "note", e.Ref + " is already defined in " + where + ": these files update it, or clash with it if they are not where it is defined"})
		}
	}
	if out.Defaults != nil {
		if len(*out.Defaults) == 0 {
			found = append(found, finding{"", 0, "note", "the files change no field filled in on the catalog's other entities"})
		}
		for _, d := range *out.Defaults {
			found = append(found, finding{d.File, d.Line, "note", d.text()})
		}
	}
	return report(found, len(out.Entities), len(files), strict, stdout, stderr)
}

// defaultsEffect is what the files change, for one rule, of the fields
// filled in on the catalog's other entities (catalog.v1 CheckResult
// defaults).
type defaultsEffect struct {
	Rule, Plugin, File                        string
	Line, Entities, Filled, Changed, Unfilled int
	Examples                                  []string
}

// maxShownExamples is how many of an effect's entities a note names.
const maxShownExamples = 3

// text is the effect in one line: "rule R (plugin) would fill 12 fields,
// change 1 and stop filling 3 on 8 entities in the catalog, such as …".
func (d defaultsEffect) text() string {
	who := d.Plugin + "'s own configuration"
	if d.Rule != "" {
		who = d.Rule + " (" + d.Plugin + ")"
	}
	var parts []string
	for _, p := range []struct {
		n    int
		verb string
	}{{d.Filled, "fill"}, {d.Changed, "change"}, {d.Unfilled, "stop filling"}} {
		if p.n == 0 {
			continue
		}
		if len(parts) == 0 {
			parts = append(parts, p.verb+" "+count(p.n, "field", "fields"))
		} else {
			parts = append(parts, p.verb+" "+strconv.Itoa(p.n))
		}
	}
	what := strings.Join(parts, ", ")
	if i := strings.LastIndex(what, ", "); i >= 0 {
		what = what[:i] + " and " + what[i+2:]
	}
	msg := who + " would " + what + " on " + count(d.Entities, "entity", "entities") + " in the catalog"
	if shown := d.Examples[:min(len(d.Examples), maxShownExamples)]; len(shown) > 0 {
		msg += ", such as " + strings.Join(shown, ", ")
		if more := d.Entities - len(shown); more > 0 {
			msg += " and " + strconv.Itoa(more) + " more"
		}
	}
	return msg
}

// schemaOnServer prints the entity contract as the kigumi at server
// applies it (catalog.v1 schema), or one kind's.
func schemaOnServer(server, kind string, stdout, stderr io.Writer) int {
	path := "/schema"
	if kind != "" {
		path += "?kind=" + url.QueryEscape(kind)
	}
	raw, err := callServer(http.MethodGet, server, path, nil, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	stdout.Write(append(bytes.TrimRight(raw, "\n"), '\n'))
	return 0
}

// callServer calls the catalog.v1 operation at path of the kigumi at
// server, with the API token in KIGUMI_API_TOKEN, else the one kigumi auth login
// stored for exactly that server, and answers its body. Warnings about the
// stored token go to stderr.
func callServer(method, server, path string, body []byte, stderr io.Writer) ([]byte, error) {
	tok, err := envToken()
	if err != nil {
		return nil, err
	}
	if tok == "" {
		if tok, err = storedToken(server, stderr); err != nil {
			return nil, err
		}
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, err := http.NewRequest(method, strings.TrimRight(server, "/")+"/api/_cap/catalog.v1"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("User-Agent", userAgent())
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct{ Code, Message string }
		}
		msg := resp.Status
		if json.Unmarshal(raw, &e) == nil && e.Error.Code != "" {
			msg += ": " + e.Error.Code + ": " + e.Error.Message
		}
		if resp.StatusCode == http.StatusUnauthorized {
			at := server
			if u, err := normalizeServer(server); err == nil {
				at = u
			}
			msg += " (sign in with kigumi auth login --server " + at + ", or set KIGUMI_API_TOKEN to an API token)"
		}
		return nil, fmt.Errorf("kigumi answered %s", msg)
	}
	return raw, nil
}
