package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// kigumi events watch shows each event, carries on from the last version
// it had when a stream ends, and from now when that version is gone.
func TestEventsWatch(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	var mu sync.Mutex
	var asked []string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("resourceVersion"))
		n := len(asked)
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Query().Get("types") != "a.b.v1,c.*" || r.URL.Query().Get("all") != "true" {
			http.Error(w, "bad request", 400)
			return
		}
		switch n {
		case 1:
			fmt.Fprint(w, "event: ready\ndata: {\"resourceVersion\":\"e.1\"}\n\n")
			fmt.Fprint(w, "id: e.2\ndata: {\"type\":\"a.b.v1\",\"source\":\"p\",\"time\":\"2026-11-22T10:00:00Z\",\"subject\":\"x:1\",\"data\":{\"n\":1},\"resourceversion\":\"e.2\"}\n\n")
			fmt.Fprint(w, "id: e.5\nevent: bookmark\ndata: {\"resourceVersion\":\"e.5\"}\n\n")
		case 2:
			w.WriteHeader(http.StatusGone)
		default:
			fmt.Fprint(w, "event: ready\ndata: {\"resourceVersion\":\"f.0\"}\n\n")
			fmt.Fprint(w, "id: f.1\ndata: {\"type\":\"c.d.v1\",\"source\":\"q\",\"time\":\"2026-11-22T10:00:01Z\",\"resourceversion\":\"f.1\"}\n\n")
			w.(http.Flusher).Flush()
			time.AfterFunc(200*time.Millisecond, cancel)
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	code := eventsCmd(ctx, []string{"watch", "--server", srv.URL, "--type", "a.b.v1", "--type", "c.*", "--all"}, &out, &errs)
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs.String())
	}
	if got := strings.Join(asked[:3], ","); got != ",e.5," {
		t.Errorf("versions asked %q", got)
	}
	o := out.String()
	for _, want := range []string{"TYPE", "a.b.v1", "x:1", `{"n":1}`, "c.d.v1"} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q:\n%s", want, o)
		}
	}
	if !strings.Contains(errs.String(), "events were missed") {
		t.Errorf("stderr %q", errs.String())
	}
}

// A refusal that retrying cannot mend ends the command.
func TestEventsWatchRefused(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":"forbidden","message":"only users with core.events.watch may hear every event"}}`)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, errs bytes.Buffer
	if code := eventsCmd(ctx, []string{"watch", "--server", srv.URL, "--all"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "core.events.watch") {
		t.Errorf("code %d: %s", code, errs.String())
	}
}
