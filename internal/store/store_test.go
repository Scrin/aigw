package store_test

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
	"github.com/Scrin/aigw/internal/store/storetest"
)

// recorder keeps what the store reports.
type recorder struct {
	observe.Nop
	mu     sync.Mutex
	ops    map[string]int
	states []observe.StoreState
	opened string
	pinged int
}

func (r *recorder) StoreOperation(op, outcome string, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ops == nil {
		r.ops = map[string]int{}
	}
	r.ops[op+"/"+outcome]++
}

func (r *recorder) StoreState(s observe.StoreState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = append(r.states, s)
}

func (r *recorder) StoreOpened(driver string, _ int) { r.mu.Lock(); r.opened = driver; r.mu.Unlock() }
func (r *recorder) StorePinged(time.Time, int64)     { r.mu.Lock(); r.pinged++; r.mu.Unlock() }

func (r *recorder) op(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ops[key]
}

func (r *recorder) lastState() observe.StoreState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.states[len(r.states)-1]
}

func newOpen(t *testing.T, f *storetest.Faulty, onChange func(bool)) (*store.Handle, *recorder) {
	t.Helper()
	cfg := config.Default()
	cfg.Store.Driver = "memory"
	cfg.Store.PingTimeout = config.Duration(50 * time.Millisecond)
	rec := &recorder{}
	h, err := store.Open(context.Background(), store.OpenOptions{
		Config: cfg, Drivers: []store.Driver{f}, Observer: rec, Clock: clock.Real{}, Version: "test", OnChange: onChange,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h, rec
}

func TestOpenCountsItsSteps(t *testing.T) {
	h, rec := newOpen(t, &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}, nil)
	if rec.op("open/ok") != 1 || rec.op("migrate/ok") != store.SchemaVersion {
		t.Errorf("operations %v", rec.ops)
	}
	if rec.opened != "memory" || h.Info().Driver != "memory" {
		t.Errorf("opened %q", rec.opened)
	}
	if s := rec.lastState(); !s.Up {
		t.Errorf("a store just opened is up: %+v", s)
	}
	if h.Health().Err() != nil {
		t.Error("Err while up")
	}
}

func TestOpenFailures(t *testing.T) {
	ms := memory.New()
	held, _, err := memory.Driver{Store: ms}.Open(context.Background(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	for _, tc := range []struct {
		name string
		d    store.Driver
		key  string
	}{
		{"locked", memory.Driver{Store: ms}, "open/locked"},
		{"migration", failing{&store.OpError{Op: "migrate", Err: errors.New("bad migration")}}, "migrate/error"},
		{"timeout", failing{context.DeadlineExceeded}, "open/timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Store.Driver = tc.d.Name()
			rec := &recorder{}
			_, err := store.Open(context.Background(), store.OpenOptions{Config: cfg, Drivers: []store.Driver{tc.d}, Observer: rec})
			if err == nil {
				t.Fatal("opened")
			}
			if rec.op(tc.key) != 1 {
				t.Errorf("want %s counted: %v (%v)", tc.key, rec.ops, err)
			}
		})
	}
}

type failing struct{ err error }

func (failing) Name() string { return "failing" }
func (f failing) Open(context.Context, store.Options) (store.Store, store.OpenReport, error) {
	return nil, store.OpenReport{}, f.err
}

func TestHealthDownAndUp(t *testing.T) {
	f := &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}
	var mu sync.Mutex
	var changes []bool
	h, rec := newOpen(t, f, func(up bool) { mu.Lock(); changes = append(changes, up); mu.Unlock() })
	health := h.Health()
	if err := health.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.FailPings(errors.New("disk full"))
	err := health.Check(context.Background())
	if !errors.Is(err, store.ErrUnavailable) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("a failed ping: %v", err)
	}
	if health.Err() == nil {
		t.Error("Err is nil while down")
	}
	if s := rec.lastState(); s.Up || !strings.Contains(s.Err, "disk full") {
		t.Errorf("reported %+v", s)
	}
	// Still failing: no second report, no second change.
	_ = health.Check(context.Background())
	f.FailPings(nil)
	if err := health.Check(context.Background()); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if health.Err() != nil || !rec.lastState().Up {
		t.Error("not up after a successful ping")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) != 2 || changes[0] || !changes[1] {
		t.Errorf("readiness was told %v, want [false true]", changes)
	}
	if rec.op("ping/error") != 2 || rec.op("ping/ok") != 2 {
		t.Errorf("operations %v", rec.ops)
	}
	if len(rec.states) != 3 { // up at open, down, up
		t.Errorf("states %+v", rec.states)
	}
}

func TestHealthHungPing(t *testing.T) {
	f := &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}
	h, rec := newOpen(t, f, nil)
	health := h.Health()
	release := f.HangPings()
	start := time.Now()
	err := health.Check(context.Background())
	if took := time.Since(start); took > time.Second {
		t.Errorf("a hung ping held the check for %v; the timeout is 50ms", took)
	}
	if !errors.Is(err, store.ErrUnavailable) || !strings.Contains(err.Error(), "store.ping_timeout") {
		t.Fatalf("a hung ping: %v", err)
	}
	// The hung ping still runs: the next check counts it as failing without starting another.
	err = health.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "still hasn't answered") {
		t.Errorf("a check while the ping still hangs: %v", err)
	}
	if rec.op("ping/timeout") != 2 {
		t.Errorf("operations %v", rec.ops)
	}
	release()
	deadline := time.Now().Add(5 * time.Second)
	for health.Check(context.Background()) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the store didn't come back once the ping returned")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHealthRunPingsAndStops(t *testing.T) {
	f := &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}
	cfg := config.Default()
	cfg.Store.Driver = "memory"
	cfg.Store.PingInterval = config.Duration(5 * time.Millisecond)
	rec := &recorder{}
	h, err := store.Open(context.Background(), store.OpenOptions{Config: cfg, Drivers: []store.Driver{f}, Observer: rec})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.Health().Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for rec.op("ping/ok") < 3 {
		if time.Now().After(deadline) {
			t.Fatal("Run didn't ping")
		}
		time.Sleep(time.Millisecond)
	}
	f.FailPings(errors.New("gone"))
	h.Health().Kick()
	for h.Health().Err() == nil {
		if time.Now().After(deadline) {
			t.Fatal("Run didn't find the failure")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't stop")
	}
}

func TestOutcome(t *testing.T) {
	ctx := context.Background()
	for err, want := range map[error]string{
		nil: "ok", store.ErrLocked: "locked", store.ErrConflict: "conflict", store.ErrNotFound: "not_found",
		context.DeadlineExceeded: "timeout", errors.New("x"): "error",
	} {
		if got := store.Outcome(ctx, err); got != want {
			t.Errorf("Outcome(%v) = %s, want %s", err, got, want)
		}
	}
}

// TestProvidersImportOnlyWhatTheyMay keeps a provider to internal/store's interfaces and the plumbing every package
// shares: it never reaches into aigw's other parts, and nothing but cmd/aigw wires it in.
func TestProvidersImportOnlyWhatTheyMay(t *testing.T) {
	allowed := map[string]bool{}
	for _, p := range []string{"store", "store/sqlstore", "config", "clock", "observe", "logging"} {
		allowed["github.com/Scrin/aigw/internal/"+p] = true
	}
	for _, dir := range []string{"sqlite", "sqlstore", "memory"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(path, "github.com/Scrin/aigw/") && !allowed[path] {
					t.Errorf("%s imports %s; a provider may import only %v", f, path, allowed)
				}
			}
		}
	}
}

func TestHealthReloadsBeforeUp(t *testing.T) {
	f := &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}
	h, _ := newOpen(t, f, nil)
	health := h.Health()
	reloads, fail := 0, true
	health.BeforeUp(func(context.Context) error {
		reloads++
		if fail {
			return errors.New("unreadable")
		}
		return nil
	})
	_ = health.Check(context.Background())
	if reloads != 0 {
		t.Error("a reload while the store was up")
	}
	f.FailPings(errors.New("gone"))
	_ = health.Check(context.Background())
	f.FailPings(nil)
	if err := health.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "reloading") {
		t.Errorf("up again although the reload failed: %v", err)
	}
	fail = false
	if err := health.Check(context.Background()); err != nil || reloads != 2 {
		t.Errorf("after a good reload: %v, %d reloads", err, reloads)
	}
}
