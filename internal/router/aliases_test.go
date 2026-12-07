package router

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
)

// aliasRecorder records the availability the watch reports, by alias.
type aliasRecorder struct {
	observe.Nop
	mu   sync.Mutex
	last map[string]bool
}

func (r *aliasRecorder) AliasTarget(alias, _ string, available bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last[alias] = available
}

func (r *aliasRecorder) get(alias string) (bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.last[alias]
	return v, ok
}

func TestAliasWatch(t *testing.T) {
	cfg, err := config.Parse([]byte(`
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
  - name: disc
    apis: { openai: { base_url: "http://d.example.com/v1" } }
  - name: static
    apis: { openai: { base_url: "http://s.example.com/v1" } }
    discovery: { enabled: false, models: [m1] }
aliases:
  - { name: a, target: disc/m1 }
  - { name: typo, target: disc/never }
  - { name: s, target: static/m1 }
`))
	if err != nil {
		t.Fatal(err)
	}
	reg := backend.NewRegistry(cfg)
	var buf bytes.Buffer
	var mu sync.Mutex
	logger, err := logging.New(logging.Options{Writer: lockedWriter{&mu, &buf}, Format: "json", Levels: logging.Levels{Level: logging.LevelInfo}})
	if err != nil {
		t.Fatal(err)
	}
	logs := func() string { mu.Lock(); defer mu.Unlock(); s := buf.String(); buf.Reset(); return s }
	rec := &aliasRecorder{last: map[string]bool{}}
	r := &Router{States: reg, Aliases: Targets(cfg.Aliases)}
	w := NewAliasWatch(r, cfg.Aliases, rec, logger.Component(logging.Discovery))
	ctx := context.Background()

	w.Start()
	for alias, want := range map[string]bool{"a": false, "typo": false, "s": true} {
		if got, ok := rec.get(alias); !ok || got != want {
			t.Errorf("at start, %s = %v (reported %v), want %v", alias, got, ok, want)
		}
	}
	if l := logs(); l != "" {
		t.Errorf("start logged: %s", l)
	}

	// A failed first poll: the backend isn't ready, which its own logs report; the aliases stay unavailable quietly.
	reg.Update("disc", nil, false, time.Now())
	if missing, watched := w.Polled(ctx, "disc"); !watched || missing != 2 {
		t.Errorf("failed first poll: %d %v", missing, watched)
	}
	if l := logs(); l != "" {
		t.Errorf("a backend that isn't ready logged alias lines: %s", l)
	}

	// The first successful poll: a's target is there, typo's never was.
	reg.Update("disc", []api.ModelInfo{{ID: "m1"}}, true, time.Now())
	if missing, _ := w.Polled(ctx, "disc"); missing != 1 {
		t.Errorf("first poll: %d missing, want 1", missing)
	}
	l := logs()
	if !strings.Contains(l, `"msg":"alias target missing"`) || !strings.Contains(l, `"alias":"typo"`) || strings.Contains(l, `"alias":"a"`) {
		t.Errorf("first poll should warn about typo only: %s", l)
	}
	if got, _ := rec.get("a"); !got {
		t.Error("a should be available")
	}

	// The same list again: nothing changes, nothing is logged again.
	reg.Update("disc", []api.ModelInfo{{ID: "m1"}}, true, time.Now())
	w.Polled(ctx, "disc")
	if l := logs(); l != "" {
		t.Errorf("an unchanged list logged: %s", l)
	}

	// a's target vanishes, then comes back.
	reg.Update("disc", []api.ModelInfo{{ID: "other"}}, true, time.Now())
	w.Polled(ctx, "disc")
	if l := logs(); !strings.Contains(l, `"level":"WARN","msg":"alias target missing"`) || !strings.Contains(l, `"target":"disc/m1"`) {
		t.Errorf("a vanishing target should warn: %s", l)
	}
	if got, _ := rec.get("a"); got {
		t.Error("a should be unavailable")
	}
	// A failed poll keeps the last good list, as routing does: still unavailable, no new line.
	reg.Update("disc", nil, false, time.Now())
	w.Polled(ctx, "disc")
	if l := logs(); l != "" {
		t.Errorf("a failed poll logged: %s", l)
	}
	reg.Update("disc", []api.ModelInfo{{ID: "m1"}}, true, time.Now())
	w.Polled(ctx, "disc")
	if l := logs(); !strings.Contains(l, `"level":"NOTICE","msg":"alias target back"`) || !strings.Contains(l, `"alias":"a"`) {
		t.Errorf("a returning target should be a NOTICE: %s", l)
	}
	if got, _ := rec.get("a"); !got {
		t.Error("a should be available again")
	}

	if _, watched := w.Polled(ctx, "nobody"); watched {
		t.Error("a backend no alias targets isn't watched")
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
