package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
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
	raw, err := callServer(http.MethodPost, server, "/check", body)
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
	return report(found, len(out.Entities), len(files), strict, stdout, stderr)
}

// schemaOnServer prints the entity contract as the kigumi at server
// applies it (catalog.v1 schema), or one kind's.
func schemaOnServer(server, kind string, stdout, stderr io.Writer) int {
	path := "/schema"
	if kind != "" {
		path += "?kind=" + url.QueryEscape(kind)
	}
	raw, err := callServer(http.MethodGet, server, path, nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	stdout.Write(append(bytes.TrimRight(raw, "\n"), '\n'))
	return 0
}

// callServer calls the catalog.v1 operation at path of the kigumi at
// server, with the API token in KIGUMI_API_TOKEN, and answers its body.
func callServer(method, server, path string, body []byte) ([]byte, error) {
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
	if tok := os.Getenv("KIGUMI_API_TOKEN"); tok != "" {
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
			msg += " (set KIGUMI_API_TOKEN to an API token)"
		}
		return nil, fmt.Errorf("kigumi answered %s", msg)
	}
	return raw, nil
}
