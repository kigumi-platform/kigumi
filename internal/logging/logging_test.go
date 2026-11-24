package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

func TestLevels(t *testing.T) {
	var buf bytes.Buffer
	core := New(&buf, false, slog.LevelInfo, slog.LevelDebug)
	plugin := WithLevel(core.With("plugin", "docs"), slog.LevelDebug)
	quiet := WithLevel(core, slog.LevelError)
	core.Debug("core debug")
	core.Info("core info")
	plugin.Debug("plugin debug")
	quiet.Warn("quiet warn")
	out := buf.String()
	for _, want := range []string{`"msg":"core info"`, `"msg":"plugin debug","plugin":"docs"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in %s", want, out)
		}
	}
	for _, not := range []string{"core debug", "quiet warn"} {
		if strings.Contains(out, not) {
			t.Errorf("%s logged", not)
		}
	}

	buf.Reset()
	New(&buf, true, slog.LevelInfo, slog.LevelInfo).Info("hi", "k", "v")
	if !strings.Contains(buf.String(), "level=INFO msg=hi k=v") {
		t.Errorf("text: %s", buf.String())
	}
	other := slog.New(slog.DiscardHandler)
	if WithLevel(other, slog.LevelDebug) != other {
		t.Errorf("a logger New did not make is changed")
	}
}

// TestTraceIDs: a line logged within a span names it; one outside does not.
func TestTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, false, slog.LevelInfo, slog.LevelInfo)
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})
	l.InfoContext(trace.ContextWithSpanContext(context.Background(), sc), "in", "k", "v")
	if want := `"msg":"in","k":"v","trace_id":"01000000000000000000000000000000","span_id":"0200000000000000"`; !strings.Contains(buf.String(), want) {
		t.Errorf("no %s in %s", want, buf.String())
	}
	buf.Reset()
	l.InfoContext(context.Background(), "out")
	if strings.Contains(buf.String(), "trace_id") {
		t.Errorf("ids outside a span: %s", buf.String())
	}
}

// TestFormatsMatchConfig: the formats and schemas the config takes are
// the ones Open writes.
func TestFormatsMatchConfig(t *testing.T) {
	for _, c := range [][2]string{{config.LogJSON, FormatJSON}, {config.LogText, FormatText}, {config.SchemaOTel, SchemaOTel}, {config.SchemaECS, SchemaECS}} {
		if c[0] != c[1] {
			t.Errorf("config %q, logging %q", c[0], c[1])
		}
	}
}
