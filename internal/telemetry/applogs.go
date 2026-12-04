package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"

	"github.com/Scrin/aigw/internal/logging"
)

// slogHandler sends slog records as OTLP log records: aigw's own log lines, when telemetry.logs.app_logs is on.
// Levels are checked by aigw's logging before a record gets here.
type slogHandler struct {
	logger otellog.Logger
	attrs  []attribute.KeyValue
	prefix string
}

// NewSlogHandler returns a slog handler that emits through logger.
func NewSlogHandler(logger otellog.Logger) slog.Handler { return &slogHandler{logger: logger} }

func (h *slogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	var rec otellog.Record
	rec.SetTimestamp(r.Time)
	rec.SetObservedTimestamp(time.Now())
	rec.SetBody(attribute.StringValue(r.Message))
	rec.SetSeverity(severity(r.Level))
	rec.SetSeverityText(logging.Name(r.Level))
	rec.AddAttributes(h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		rec.AddAttributes(convertAttr(h.prefix, a)...)
		return true
	})
	h.logger.Emit(ctx, rec)
	return nil
}

func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := &slogHandler{logger: h.logger, prefix: h.prefix, attrs: append([]attribute.KeyValue(nil), h.attrs...)}
	for _, a := range attrs {
		out.attrs = append(out.attrs, convertAttr(h.prefix, a)...)
	}
	return out
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	return &slogHandler{logger: h.logger, attrs: h.attrs, prefix: h.prefix + name + "."}
}

func severity(l slog.Level) otellog.Severity {
	switch {
	case l <= logging.LevelTrace:
		return otellog.SeverityTrace
	case l <= logging.LevelDebug:
		return otellog.SeverityDebug
	case l <= logging.LevelInfo:
		return otellog.SeverityInfo
	case l <= logging.LevelNotice:
		return otellog.SeverityInfo2
	case l <= logging.LevelWarn:
		return otellog.SeverityWarn
	case l <= logging.LevelError:
		return otellog.SeverityError
	default:
		return otellog.SeverityFatal
	}
}

// convertAttr turns a slog attribute into log attributes, groups flattened into dotted keys.
func convertAttr(prefix string, a slog.Attr) []attribute.KeyValue {
	v := a.Value.Resolve()
	key := prefix + a.Key
	switch v.Kind() {
	case slog.KindGroup:
		var out []attribute.KeyValue
		p := key + "."
		if a.Key == "" {
			p = prefix
		}
		for _, g := range v.Group() {
			out = append(out, convertAttr(p, g)...)
		}
		return out
	case slog.KindString:
		return []attribute.KeyValue{attribute.String(key, v.String())}
	case slog.KindInt64:
		return []attribute.KeyValue{attribute.Int64(key, v.Int64())}
	case slog.KindUint64:
		return []attribute.KeyValue{attribute.Int64(key, int64(v.Uint64()))} //nolint:gosec // counts never reach 2^63
	case slog.KindFloat64:
		return []attribute.KeyValue{attribute.Float64(key, v.Float64())}
	case slog.KindBool:
		return []attribute.KeyValue{attribute.Bool(key, v.Bool())}
	case slog.KindDuration:
		return []attribute.KeyValue{attribute.String(key, v.Duration().String())}
	case slog.KindTime:
		return []attribute.KeyValue{attribute.String(key, v.Time().UTC().Format(time.RFC3339Nano))}
	default:
		if err, ok := v.Any().(error); ok {
			return []attribute.KeyValue{attribute.String(key, err.Error())}
		}
		if ss, ok := v.Any().([]string); ok {
			return []attribute.KeyValue{attribute.String(key, strings.Join(ss, ","))}
		}
		return []attribute.KeyValue{attribute.String(key, fmt.Sprint(v.Any()))}
	}
}
