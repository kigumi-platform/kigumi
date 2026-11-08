package logging

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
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
