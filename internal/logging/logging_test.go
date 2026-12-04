package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestLevelsPerComponent(t *testing.T) {
	levels, err := ParseLevels("info", map[string]string{"discovery": "debug", "auth": "warn"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	l, err := New(Options{Writer: &buf, Levels: levels})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	counted := map[string]int{}
	l.CountLines(func(level, component string) {
		mu.Lock()
		defer mu.Unlock()
		counted[level+"/"+component]++
	})
	l.Component(Discovery).Debug("polled")
	l.Component(Auth).Info("hidden")
	l.Component(Auth).Warn("shown")
	l.Component(Main).Debug("hidden")
	l.Component(Main).Log(context.Background(), LevelNotice, "started")
	out := buf.String()
	for _, want := range []string{`"msg":"polled"`, `"level":"DEBUG"`, `"msg":"shown"`, `"level":"NOTICE"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hidden") {
		t.Errorf("a line below its component's level was written:\n%s", out)
	}
	if counted["DEBUG/discovery"] != 1 || counted["NOTICE/main"] != 1 || counted["INFO/auth"] != 0 {
		t.Errorf("counted %v", counted)
	}
	if levels.Lowest() != LevelDebug {
		t.Error("Lowest")
	}
	if _, err := ParseLevels("info", map[string]string{"nowhere": "debug"}); err == nil {
		t.Error("unknown component accepted")
	}
	if _, err := New(Options{Writer: &buf, Format: "xml"}); err == nil {
		t.Error("unknown format accepted")
	}
}

type captured struct {
	mu      sync.Mutex
	records []slog.Record
	attrs   []slog.Attr
}

func (c *captured) Enabled(context.Context, slog.Level) bool { return true }
func (c *captured) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r)
	return nil
}

func (c *captured) WithAttrs(a []slog.Attr) slog.Handler { c.attrs = append(c.attrs, a...); return c }
func (c *captured) WithGroup(string) slog.Handler        { return c }

func TestTraceIDsAndExtraHandler(t *testing.T) {
	var buf bytes.Buffer
	l, _ := New(Options{Writer: &buf, Levels: Levels{Level: LevelInfo}})
	extra := &captured{}
	log := l.Component(Gateway)
	l.AlsoTo(extra) // set after the component logger was made, as serve does
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	log.InfoContext(ctx, "request", "status", 200)
	if !strings.Contains(buf.String(), `"trace_id":"01000000000000000000000000000000"`) {
		t.Errorf("no trace id:\n%s", buf.String())
	}
	if len(extra.records) != 1 || extra.records[0].Message != "request" {
		t.Fatalf("extra handler got %d records", len(extra.records))
	}
	found := false
	for _, a := range extra.attrs {
		if a.Key == "component" && a.Value.String() == Gateway {
			found = true
		}
	}
	if !found {
		t.Error("the extra handler didn't get the component attribute")
	}
}
