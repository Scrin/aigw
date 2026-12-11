// Package logging decides what aigw logs and how it's written: seven levels from TRACE to CRITICAL, and a level per
// component. Everything logs through log/slog; components get a logger with their name in the "component" attribute.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel/trace"
)

// The levels, at slog's distances. TRACE, NOTICE and CRITICAL are aigw's additions.
const (
	LevelTrace    = slog.Level(-8)
	LevelDebug    = slog.LevelDebug
	LevelInfo     = slog.LevelInfo
	LevelNotice   = slog.Level(2)
	LevelWarn     = slog.LevelWarn
	LevelError    = slog.LevelError
	LevelCritical = slog.Level(12)
)

var levels = []slog.Level{LevelTrace, LevelDebug, LevelInfo, LevelNotice, LevelWarn, LevelError, LevelCritical}

// Names are the levels' names, lowest first, as the config takes them.
var Names = []string{"trace", "debug", "info", "notice", "warn", "error", "critical"}

// ParseLevel returns the level named s, in any case.
func ParseLevel(s string) (slog.Level, error) {
	if i := slices.Index(Names, strings.ToLower(strings.TrimSpace(s))); i >= 0 {
		return levels[i], nil
	}
	return 0, fmt.Errorf("unknown log level %q (want one of %s)", s, strings.Join(Names, ", "))
}

// Name returns a level's name in capitals, as log lines carry it.
func Name(l slog.Level) string {
	if i := slices.Index(levels, l); i >= 0 {
		return strings.ToUpper(Names[i])
	}
	return l.String()
}

// The components: the parts of aigw that log under their own name, each with its own level.
const (
	Main      = "main"
	Config    = "config"
	Server    = "server"
	Auth      = "auth"
	Gateway   = "gateway"
	Backend   = "backend"
	Discovery = "discovery"
	Telemetry = "telemetry"
	UI        = "ui"
	Store     = "store"
)

// Components lists every component.
var Components = []string{Main, Config, Server, Auth, Gateway, Backend, Discovery, Telemetry, UI, Store}

// Levels is a level for everything, and levels for single components that override it.
type Levels struct {
	Level      slog.Level
	Components map[string]slog.Level
}

// ParseLevels reads a level and per-component levels by name.
func ParseLevels(level string, components map[string]string) (Levels, error) {
	l, err := ParseLevel(level)
	if err != nil {
		return Levels{}, err
	}
	out := Levels{Level: l, Components: map[string]slog.Level{}}
	for _, name := range slices.Sorted(maps.Keys(components)) {
		if !slices.Contains(Components, name) {
			return Levels{}, fmt.Errorf("unknown component %q (want one of %s)", name, strings.Join(Components, ", "))
		}
		cl, err := ParseLevel(components[name])
		if err != nil {
			return Levels{}, fmt.Errorf("%s: %w", name, err)
		}
		out.Components[name] = cl
	}
	return out, nil
}

// For returns the level a component logs at.
func (l Levels) For(component string) slog.Level {
	if cl, ok := l.Components[component]; ok {
		return cl
	}
	return l.Level
}

// Lowest returns the lowest level anything logs at, which decides whether TRACE logging is on anywhere.
func (l Levels) Lowest() slog.Level {
	low := l.Level
	for _, cl := range l.Components {
		low = min(low, cl)
	}
	return low
}

// LineCounter is told about every line a logger writes: its level's name and its component, or "" for none.
type LineCounter func(level, component string)

// Options configure a logger.
type Options struct {
	Writer io.Writer
	// Format is "json" or "text".
	Format string
	Levels Levels
	// Extra, when set, also gets every line that passes the level check: the OTLP log export of aigw's own lines.
	Extra slog.Handler
}

// Logger is the root logger and the hooks set on it after it's made.
type Logger struct {
	*slog.Logger
	state *state
}

type state struct {
	levels Levels
	lines  atomic.Pointer[LineCounter]
	extra  atomic.Pointer[slog.Handler]
}

// New returns a root logger.
func New(o Options) (*Logger, error) {
	ho := &slog.HandlerOptions{Level: slog.Level(-100), ReplaceAttr: replaceAttr}
	var inner slog.Handler
	switch o.Format {
	case "", "json":
		inner = slog.NewJSONHandler(o.Writer, ho)
	case "text":
		inner = slog.NewTextHandler(o.Writer, ho)
	default:
		return nil, fmt.Errorf("unknown log format %q (want json or text)", o.Format)
	}
	st := &state{levels: o.Levels}
	if o.Extra != nil {
		st.extra.Store(&o.Extra)
	}
	return &Logger{Logger: slog.New(&handler{inner: inner, st: st}), state: st}, nil
}

// CountLines has f told about every line written from now on.
func (l *Logger) CountLines(f LineCounter) { l.state.lines.Store(&f) }

// AlsoTo sends every line written from now on to h too, besides the writer.
func (l *Logger) AlsoTo(h slog.Handler) { l.state.extra.Store(&h) }

// Component returns the logger for a component.
func (l *Logger) Component(name string) *slog.Logger { return l.With("component", name) }

// Discard returns a logger that writes nothing, for components given none.
func Discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// Or returns log, or a logger that writes nothing when log is nil.
func Or(log *slog.Logger) *slog.Logger {
	if log == nil {
		return Discard()
	}
	return log
}

// handler passes a record on when its level reaches its component's.
type handler struct {
	inner slog.Handler
	// extraOps repeat this handler's attributes and groups on the extra handler, which can change after they're added.
	extraOps  []func(slog.Handler) slog.Handler
	st        *state
	component string
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.st.levels.For(h.component)
}

// Handle writes the record, with the trace and span it was logged in when that trace is sampled, so a log line
// leads to its trace.
func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if count := h.st.lines.Load(); count != nil {
		(*count)(Name(r.Level), h.component)
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() && sc.IsSampled() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	if extra := h.st.extra.Load(); extra != nil {
		x := *extra
		for _, op := range h.extraOps {
			x = op(x)
		}
		_ = x.Handle(ctx, r.Clone())
	}
	return h.inner.Handle(ctx, r)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	component := h.component
	for _, a := range attrs {
		if a.Key == "component" {
			component = a.Value.String()
		}
	}
	ops := append(slices.Clone(h.extraOps), func(x slog.Handler) slog.Handler { return x.WithAttrs(attrs) })
	return &handler{inner: h.inner.WithAttrs(attrs), extraOps: ops, st: h.st, component: component}
}

func (h *handler) WithGroup(name string) slog.Handler {
	ops := append(slices.Clone(h.extraOps), func(x slog.Handler) slog.Handler { return x.WithGroup(name) })
	return &handler{inner: h.inner.WithGroup(name), extraOps: ops, st: h.st, component: h.component}
}

// replaceAttr names aigw's levels, writes times in UTC and durations as Go duration strings, which people read and
// LogQL's unwrap duration() parses.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.LevelKey:
			if l, ok := a.Value.Any().(slog.Level); ok {
				return slog.String(slog.LevelKey, Name(l))
			}
		case slog.TimeKey:
			if a.Value.Kind() == slog.KindTime {
				return slog.Time(slog.TimeKey, a.Value.Time().UTC())
			}
		}
	}
	if a.Value.Kind() == slog.KindDuration {
		return slog.String(a.Key, a.Value.Duration().String())
	}
	if err, ok := a.Value.Any().(error); ok && a.Key == "err" {
		return slog.String(a.Key, err.Error())
	}
	return a
}
