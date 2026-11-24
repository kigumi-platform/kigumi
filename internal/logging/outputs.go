package logging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Options say where core logs: always to Stderr, and to a file when
// File.Path is set; access lines go to AccessFile when it is set, else
// with the rest.
type Options struct {
	Stderr       io.Writer
	Format       string // on Stderr: FormatJSON (default) or FormatText
	Schema       string // on Stderr: SchemaOTel (default) or SchemaECS
	Level, Floor slog.Level
	File         FileOptions
	// AccessFile is a file of the access lines alone, formatted and
	// rotated as File says.
	AccessFile string
	// Sinks take every line as well, the access lines included, such as
	// the OTLP export's.
	Sinks []slog.Handler
}

// FileOptions are a log file's path, format and rotation.
type FileOptions struct {
	Path     string
	Format   string // FormatJSON (default) or FormatText
	Schema   string // SchemaOTel (default) or SchemaECS
	MaxSize  int64  // bytes; 0 never rotates
	MaxFiles int
}

// Outputs are core's loggers and the files they write.
type Outputs struct {
	// Logger is core's logger, for plugins' lines too.
	Logger *slog.Logger
	// Access is the logger of the access lines.
	Access *slog.Logger
	files  map[string]*File // by the name the metric gives it: log, access
}

// Open opens the files o names and builds the loggers. A file whose
// directory does not exist is an error.
func Open(o Options) (*Outputs, error) {
	out := &Outputs{files: map[string]*File{}}
	hopts := &slog.HandlerOptions{Level: min(o.Level, o.Floor)}
	stderr := handler(o.Stderr, o.Format, o.Schema, hopts)
	sinks := []slog.Handler{stderr}
	if o.File.Path != "" {
		f, err := OpenFile(o.File.Path, o.File.MaxSize, o.File.MaxFiles)
		if err != nil {
			return nil, err
		}
		out.files["log"] = f
		sinks = append(sinks, &fileHandler{handler(f, o.File.Format, o.File.Schema, hopts), f, stderr})
	}
	sinks = append(sinks, o.Sinks...)
	var main slog.Handler = sinks[0]
	if len(sinks) > 1 {
		main = fanout(sinks)
	}
	out.Logger = slog.New(&levelHandler{main, o.Level})
	out.Access = out.Logger
	if o.AccessFile != "" {
		f, err := OpenFile(o.AccessFile, o.File.MaxSize, o.File.MaxFiles)
		if err != nil {
			out.Close()
			return nil, err
		}
		out.files["access"] = f
		var access slog.Handler = &fileHandler{handler(f, o.File.Format, o.File.Schema, hopts), f, stderr}
		if len(o.Sinks) > 0 {
			access = fanout(append([]slog.Handler{access}, o.Sinks...))
		}
		out.Access = slog.New(&levelHandler{access, o.Level})
	}
	return out, nil
}

// Log formats, how a line is written.
const (
	FormatJSON = "json"
	FormatText = "text" // logfmt, for a terminal
)

// Log schemas, what a line's fields are named.
const (
	SchemaOTel = "otel" // OpenTelemetry's semantic conventions, as core names them
	SchemaECS  = "ecs"  // the Elastic Common Schema
)

// handler writes lines to w in format, their fields named as schema says:
// the schema maps core's names under the encoder, so any format takes any
// schema.
func handler(w io.Writer, format, schema string, opts *slog.HandlerOptions) slog.Handler {
	o := *opts
	var extra []slog.Attr
	if schema == SchemaECS {
		o.ReplaceAttr = ecsAttr
		extra = ecsAttrs
	}
	var h slog.Handler = slog.NewJSONHandler(w, &o)
	if format == FormatText {
		h = slog.NewTextHandler(w, &o)
	}
	if extra != nil {
		h = h.WithAttrs(extra)
	}
	return h
}

// Reopen opens every file again, as after logrotate moved them.
func (o *Outputs) Reopen() error {
	var errs []error
	for _, f := range o.files {
		errs = append(errs, f.Reopen())
	}
	return errors.Join(errs...)
}

// Close closes the files.
func (o *Outputs) Close() error {
	var errs []error
	for _, f := range o.files {
		errs = append(errs, f.Close())
	}
	return errors.Join(errs...)
}

var writeErrorsDesc = prometheus.NewDesc("kigumi_log_write_errors_total",
	"Log lines that could not be written to a log file, such as on a full disk, by file (log or access); they still reach stderr.", []string{"file"}, nil)

// Collector counts the failed writes of each file.
func (o *Outputs) Collector() prometheus.Collector { return writeErrors{o} }

type writeErrors struct{ o *Outputs }

func (c writeErrors) Describe(ch chan<- *prometheus.Desc) { ch <- writeErrorsDesc }

func (c writeErrors) Collect(ch chan<- prometheus.Metric) {
	for name, f := range c.o.files {
		ch <- prometheus.MustNewConstMetric(writeErrorsDesc, prometheus.CounterValue, float64(f.Errors()), name)
	}
}

// fanout passes each record on to every handler.
type fanout []slog.Handler

func (h fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, s := range h {
		if s.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (h fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, s := range h {
		if s.Enabled(ctx, r.Level) {
			errs = append(errs, s.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (h fanout) WithAttrs(as []slog.Attr) slog.Handler {
	out := make(fanout, len(h))
	for i, s := range h {
		out[i] = s.WithAttrs(as)
	}
	return out
}

func (h fanout) WithGroup(name string) slog.Handler {
	out := make(fanout, len(h))
	for i, s := range h {
		out[i] = s.WithGroup(name)
	}
	return out
}

// fileHandler writes to a log file and tells of a write that failed on
// stderr, at most once a minute, so a full disk is seen but not repeated
// on every line.
type fileHandler struct {
	slog.Handler
	f      *File
	stderr slog.Handler
}

// reportEvery is how often a file that keeps failing is told of.
const reportEvery = time.Minute

func (h *fileHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.Handler.Handle(ctx, r)
	if err == nil {
		return nil
	}
	if h.f.reportDue(time.Now()) {
		rec := slog.NewRecord(time.Now(), slog.LevelError, "cannot write the log file; its lines are lost until it can be written again, and still reach stderr", 0)
		rec.AddAttrs(slog.String("path", h.f.Path()), slog.String("error", err.Error()))
		h.stderr.Handle(ctx, rec)
	}
	return err
}

func (h *fileHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &fileHandler{h.Handler.WithAttrs(as), h.f, h.stderr}
}

func (h *fileHandler) WithGroup(name string) slog.Handler {
	return &fileHandler{h.Handler.WithGroup(name), h.f, h.stderr}
}
