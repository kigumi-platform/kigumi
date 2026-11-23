// Package logging builds core's logger and the loggers of the plugins it
// runs, which write to the same output, each at its own level.
package logging

import (
	"context"
	"io"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// New is core's logger: JSON or, with text, logfmt lines to w, at level.
// Loggers made from it with WithLevel may go down to floor, the lowest level
// any of them uses.
func New(w io.Writer, text bool, level, floor slog.Level) *slog.Logger {
	opts := &slog.HandlerOptions{Level: min(level, floor)}
	var h slog.Handler = slog.NewJSONHandler(w, opts)
	if text {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(&levelHandler{h, level})
}

// WithLevel is l at level instead of its own, as far down as the floor l was
// made with. A logger New did not make is returned as it is.
func WithLevel(l *slog.Logger, level slog.Level) *slog.Logger {
	lh, ok := l.Handler().(*levelHandler)
	if !ok {
		return l
	}
	return slog.New(&levelHandler{lh.h, level})
}

// levelHandler passes on the records at its level or above.
type levelHandler struct {
	h     slog.Handler
	level slog.Level
}

func (h *levelHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.level && h.h.Enabled(ctx, l)
}

// Handle adds trace_id and span_id when ctx is within a span, so a line
// leads to its trace.
func (h *levelHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.h.Handle(ctx, r)
}

func (h *levelHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &levelHandler{h.h.WithAttrs(as), h.level}
}

func (h *levelHandler) WithGroup(name string) slog.Handler {
	return &levelHandler{h.h.WithGroup(name), h.level}
}
