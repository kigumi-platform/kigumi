package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// TestECSMatchesSchema: the ecs format names each field of the log schema
// in docs/operations/logs.md as its ECS column says.
func TestECSMatchesSchema(t *testing.T) {
	doc, err := os.ReadFile("../../docs/operations/logs.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{} // field → its ECS name
	for line := range strings.Lines(string(doc)) {
		cells := strings.Split(line, "|")
		if len(cells) == 7 && strings.HasSuffix(strings.TrimSpace(cells[1]), " name") { // the header
			continue
		}
		if len(cells) != 7 || !strings.HasPrefix(strings.TrimSpace(cells[2]), "`") {
			continue
		}
		rows[strings.Trim(strings.TrimSpace(cells[1]), "`")] = strings.Trim(strings.TrimSpace(cells[2]), "`")
	}
	if len(rows) < 15 {
		t.Fatalf("found %d rows of the log schema", len(rows))
	}
	var buf bytes.Buffer
	l := slog.New(&levelHandler{handler(&buf, FormatJSON, SchemaECS, &slog.HandlerOptions{}), slog.LevelInfo})
	var attrs []any
	for f := range rows {
		switch f {
		case "time", "level", "msg":
		case "http.server.request.duration":
			attrs = append(attrs, slog.Float64(f, 0.25))
		default:
			attrs = append(attrs, slog.String(f, "x"))
		}
	}
	l.Info("access", attrs...)
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for f, ecs := range rows {
		if _, ok := got[ecs]; !ok {
			t.Errorf("%s: no %s in %v", f, ecs, got)
		}
	}
	for k, v := range map[string]any{"log.level": "info", "message": "access", "ecs.version": ecsVersion, "service.name": "kigumi", "event.duration": float64(250_000_000)} {
		if got[k] != v {
			t.Errorf("%s: %v, want %v", k, got[k], v)
		}
	}
	for _, old := range []string{"time", "level", "msg", "trace_id", "request_id", "http.server.request.duration"} {
		if _, ok := got[old]; ok {
			t.Errorf("%s left as it is", old)
		}
	}
}

// TestECSText: the schema is apart from the format, so text lines take
// ECS's names too.
func TestECSText(t *testing.T) {
	var buf bytes.Buffer
	slog.New(handler(&buf, FormatText, SchemaECS, &slog.HandlerOptions{})).Info("hi", "trace_id", "abc")
	s := buf.String()
	for _, want := range []string{"@timestamp=", "log.level=info", "message=hi", "trace.id=abc", "service.name=kigumi"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %s in %s", want, s)
		}
	}
}
