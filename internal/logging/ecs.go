package logging

import (
	"log/slog"
	"strings"
	"time"
)

// ecsVersion is the Elastic Common Schema the ecs format follows.
const ecsVersion = "8.11.0"

// ecsKeys are the fields that have another name in ECS than in core's
// lines, which follow OpenTelemetry's conventions.
var ecsKeys = map[string]string{
	"http.response.body.size": "http.response.body.bytes",
	"trace_id":                "trace.id",
	"span_id":                 "span.id",
	"request_id":              "http.request.id",
	"plugin":                  "kigumi.plugin",
	"error":                   "error.message",
}

// ecsAttrs are on every line in the ECS schema, as on Elastic's own
// loggers'.
var ecsAttrs = []slog.Attr{slog.String("ecs.version", ecsVersion), slog.String("service.name", "kigumi")}

func ecsAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		return slog.String("@timestamp", a.Value.Time().UTC().Format(time.RFC3339Nano))
	case slog.LevelKey:
		return slog.String("log.level", strings.ToLower(a.Value.String()))
	case slog.MessageKey:
		a.Key = "message"
	case "http.server.request.duration":
		// ECS's event.duration is in nanoseconds.
		return slog.Int64("event.duration", int64(a.Value.Float64()*float64(time.Second)))
	default:
		if k, ok := ecsKeys[a.Key]; ok {
			a.Key = k
		}
	}
	return a
}
