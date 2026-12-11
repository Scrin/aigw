package live

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
)

// keptRecorder counts what the kept view reports.
type keptRecorder struct {
	observe.Nop
	mu       sync.Mutex
	restored map[string]int
	dropped  int
	pending  int
	saved    int
}

func (r *keptRecorder) UIRestored(kind, result string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.restored == nil {
		r.restored = map[string]int{}
	}
	r.restored[kind+"/"+result] += n
}
func (r *keptRecorder) UIPersistDropped(n int)   { r.mu.Lock(); r.dropped += n; r.mu.Unlock() }
func (r *keptRecorder) UIPersistPending(n int)   { r.mu.Lock(); r.pending = n; r.mu.Unlock() }
func (r *keptRecorder) UIPersistSaved(time.Time) { r.mu.Lock(); r.saved++; r.mu.Unlock() }
func (r *keptRecorder) get(key string) int       { r.mu.Lock(); defer r.mu.Unlock(); return r.restored[key] }

func (r *keptRecorder) counts() (dropped, pending int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped, r.pending
}

// keptHub is a hub that keeps its view in l, with the test config changed by mutate.
func keptHub(t *testing.T, clk *clock.Manual, l store.Live, mutate func(*config.Config)) (*Hub, *keptRecorder) {
	t.Helper()
	cfg, err := config.Parse([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(cfg)
	}
	obs := &keptRecorder{}
	h := New(Options{
		Config: cfg, Registry: backend.NewRegistry(cfg), Clock: clk, Observer: obs, Version: "1.2.3", GoVersion: "go1.27.4",
		Runtime: func() RuntimeView { return RuntimeView{} }, Store: l,
	})
	return h, obs
}

func memLive(t *testing.T) store.Live {
	t.Helper()
	cfg := config.Default()
	s, _, err := memory.Driver{Store: memory.New()}.Open(context.Background(), store.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.Live()
}

// traffic runs a streamed call, finished, and a refused one through h, and moves the clock and the slots on.
func traffic(h *Hub, clk *clock.Manual, client string) {
	c := h.CallStarted(observe.CallStart{Arrived: clk.Now(), API: "openai_chat_completions", Client: client, ClientAddress: "192.0.2.10", UserAgent: "test/1"})
	c.Routed(observe.CallRoute{Model: "chat", Stream: true, Alias: "chat", Backend: "ollama", BackendModel: "gemma4:e2b", ModelLabel: "gemma4:e2b"})
	c.Attempt(1)
	c.Responding(200)
	c.Chunk()
	clk.Advance(500 * time.Millisecond)
	u := observe.Usage{Input: 10, Output: 5}
	c.Finished(observe.CallEnd{
		Labels: observe.GenAILabels{Backend: "ollama", Model: "gemma4:e2b", Client: client}, Outcome: "ok", Status: 200,
		Attempts: 1, Duration: 500 * time.Millisecond, Usage: &u, Cost: &observe.CallCost{Amount: 0.5, Currency: "USD", Source: "local"},
	})
	r := h.CallStarted(observe.CallStart{Arrived: clk.Now(), API: "openai_embeddings", Client: client, ClientAddress: "192.0.2.11"})
	r.Rejected("unknown_model", 404)
	clk.Advance(time.Second)
	h.Frame(true)
}

func TestKeptViewSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	l := memLive(t)
	clk := clock.NewManual(t0)
	h1, _ := keptHub(t, clk, l, nil)
	if err := h1.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	traffic(h1, clk, "agent")
	traffic(h1, clk, "restricted")
	h1.UpstreamAttempt("ollama", "ok")
	clk.Advance(10 * time.Second)
	h1.Frame(true)
	if err := h1.Save(ctx); err != nil {
		t.Fatal(err)
	}
	before := h1.Totals()
	recent1 := h1.recentNewest()
	savedAt := clk.Now()

	clk.Advance(30 * time.Second) // aigw is down for a while
	h2, obs := keptHub(t, clk, l, nil)
	if err := h2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	after := h2.Totals()
	if after.Requests != before.Requests || after.Tokens != before.Tokens || after.Cost["USD"] != before.Cost["USD"] || after.Rejected["unknown_model"] != 2 {
		t.Errorf("totals before %+v, after %+v", before, after)
	}
	if got := h2.recentNewest(); len(got) != len(recent1) || got[0].ID != recent1[0].ID || got[len(got)-1].ID != recent1[len(recent1)-1].ID {
		t.Errorf("the ring came back as %v, was %v", ids(got), ids(recent1))
	}
	if got := h2.recentNewest()[0]; got.ClientAddress != "192.0.2.11" || got.Ended == nil {
		t.Errorf("a restored request: %+v", got)
	}
	if b := h2.backends["ollama"].t; b.Attempts["ok"] != 1 || b.Requests != 2 {
		t.Errorf("the backend's totals: %+v", b)
	}
	if c := h2.clients["agent"].t; c.Requests != 1 {
		t.Errorf("a client's totals: %+v", c)
	}
	if m := h2.models["ollama/gemma4:e2b"]; m == nil || m.t.Requests != 2 {
		t.Errorf("a model's totals: %+v", m)
	}
	srv := h2.serverView()
	if !srv.Since.Equal(t0) || !srv.Kept || srv.Restored == nil || srv.Restored.Requests != 3 || !srv.Restored.Until.Equal(savedAt) {
		t.Errorf("server view: since %v kept %v restored %+v", srv.Since, srv.Kept, srv.Restored)
	}
	// The history: the slots from before the restart are in the window, the downtime's are empty.
	hist := h2.history(t0, clk.Now())
	var reqs int64
	for _, s := range hist.Global {
		reqs += s.Requests
	}
	if reqs != 2 {
		t.Errorf("the restored history holds %d requests, want 2", reqs)
	}
	// IDs carry on.
	c := h2.CallStarted(observe.CallStart{Arrived: clk.Now(), API: "openai_chat_completions", Client: "agent"})
	c.Rejected("bad_model", 400)
	if id := h2.recentNewest()[0].ID; parseID(id) <= parseID(recent1[0].ID) {
		t.Errorf("a new request's ID %s doesn't follow the restored %s", id, recent1[0].ID)
	}
	if obs.get("requests/restored") != 3 || obs.get("groups/dropped") != 0 {
		t.Errorf("restored %v", obs.restored)
	}
}

func ids(vs []RequestView) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.ID)
	}
	return out
}

func TestRestoreDropsWhatTheConfigLost(t *testing.T) {
	ctx := context.Background()
	l := memLive(t)
	clk := clock.NewManual(t0)
	h1, _ := keptHub(t, clk, l, nil)
	traffic(h1, clk, "restricted")
	if err := h1.Save(ctx); err != nil {
		t.Fatal(err)
	}
	// The next aigw has no client restricted, no backend vllm, no alias, and a coarser resolution.
	h2, obs := keptHub(t, clk, l, func(c *config.Config) {
		c.Clients = c.Clients[:1]
		c.Backends = c.Backends[:1]
		c.Aliases = nil
		c.UI.History.Resolution = config.Duration(2 * time.Second)
	})
	if err := h2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if obs.get("groups/dropped") != 2 { // the client and the alias; vllm had no traffic, so nothing of it was kept
		t.Errorf("groups dropped %d: %v", obs.get("groups/dropped"), obs.restored)
	}
	if obs.get("slots/dropped") == 0 {
		t.Errorf("fine slots at the old resolution weren't dropped: %v", obs.restored)
	}
	if h2.recentNewest()[0].Client != "restricted" {
		t.Error("requests naming a removed client are history, and stay")
	}
	// The first save sends every group, so the store drops the ones no longer configured.
	if err := h2.Save(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := l.Load(ctx, "default", store.LiveQuery{Requests: 10})
	for _, g := range st.Groups {
		if g.Kind == kindClient && g.Name == "restricted" {
			t.Error("the store still keeps a removed client's totals")
		}
	}
}

// failingLive fails saves while fail is set, and can block them.
type failingLive struct {
	store.Live
	mu    sync.Mutex
	fail  bool
	block chan struct{}
}

func (f *failingLive) Save(ctx context.Context, instance string, b store.LiveBatch) error {
	f.mu.Lock()
	fail, block := f.fail, f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	if fail {
		return errors.New("disk full")
	}
	return f.Live.Save(ctx, instance, b)
}

func TestFailedSavesKeepWhatWaitsUpToTheRing(t *testing.T) {
	ctx := context.Background()
	f := &failingLive{Live: memLive(t), fail: true}
	clk := clock.NewManual(t0)
	h, obs := keptHub(t, clk, f, nil)
	traffic(h, clk, "agent") // two requests
	if err := h.Save(ctx); err == nil {
		t.Fatal("a failing save succeeded")
	}
	if _, pending := obs.counts(); pending != 2 {
		t.Errorf("pending %d after a failed save, want 2", pending)
	}
	traffic(h, clk, "agent") // two more: four waiting, past ui.recent_requests (3)
	if dropped, _ := obs.counts(); dropped != 1 {
		t.Errorf("dropped %d, want 1", dropped)
	}
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	if err := h.Save(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := f.Load(ctx, "default", store.LiveQuery{Requests: 10})
	if len(st.Requests) != 3 {
		t.Errorf("saved %d requests, want the 3 that waited", len(st.Requests))
	}
	if in := h.internals(); in.Store != nil {
		t.Error("store figures without a store's report") // the hub saves without an observe.Store here
	}
}

func TestASaveNeverHoldsUpTheGateway(t *testing.T) {
	ctx := context.Background()
	f := &failingLive{Live: memLive(t), block: make(chan struct{})}
	clk := clock.NewManual(t0)
	h, _ := keptHub(t, clk, f, nil)
	traffic(h, clk, "agent")
	saved := make(chan error)
	go func() { saved <- h.Save(ctx) }()
	time.Sleep(10 * time.Millisecond) // the save is in the store now, blocked
	done := make(chan struct{})
	go func() { traffic(h, clk, "agent"); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("calls waited for a blocked save")
	}
	close(f.block)
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	// What ended during the save goes in the next one.
	if err := h.Save(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := f.Load(ctx, "default", store.LiveQuery{Requests: 10})
	if len(st.Requests) != 3 { // the ring holds 3
		t.Errorf("saved %d", len(st.Requests))
	}
}

func TestWithoutClientDetails(t *testing.T) {
	ctx := context.Background()
	l := memLive(t)
	clk := clock.NewManual(t0)
	h1, _ := keptHub(t, clk, l, nil)
	traffic(h1, clk, "agent")
	if err := h1.Save(ctx); err != nil {
		t.Fatal(err)
	}
	h2, _ := keptHub(t, clk, l, func(c *config.Config) { c.Store.Live.ClientDetails = false })
	if err := h2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if v := h2.recentNewest()[0]; v.ClientAddress != "" || v.UserAgent != "" {
		t.Errorf("a restored request kept its client details: %+v", v)
	}
	traffic(h2, clk, "agent")
	if err := h2.Save(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := l.Load(ctx, "default", store.LiveQuery{Requests: 10})
	for _, r := range st.Requests {
		var d savedRequest
		_ = json.Unmarshal(r.Doc, &d)
		if d.R.ClientAddress != "" || d.R.UserAgent != "" || strings.Contains(string(r.Doc), "192.0.2") {
			t.Errorf("a saved request has client details: %s", r.Doc)
		}
	}
}

func TestRestoreFailureStartsEmpty(t *testing.T) {
	clk := clock.NewManual(t0)
	h, _ := keptHub(t, clk, brokenLive{}, nil)
	if err := h.Restore(context.Background()); err == nil {
		t.Fatal("no error from a load that failed")
	}
	if len(h.recentNewest()) != 0 || h.restored != nil || !h.persist.allGroups {
		t.Errorf("after a failed load: recent %d, restored %+v", len(h.recentNewest()), h.restored)
	}
}

type brokenLive struct{ store.Live }

func (brokenLive) Load(context.Context, string, store.LiveQuery) (store.LiveState, error) {
	return store.LiveState{}, errors.New("unreadable")
}

// echoHandler is a log handler that reports to the hub, as the OTLP app logs' pipeline does through the tee.
type echoHandler struct{ h **Hub }

func (e echoHandler) Enabled(context.Context, slog.Level) bool { return true }
func (e echoHandler) Handle(context.Context, slog.Record) error {
	(*e.h).TelemetryQueue("logs", 1)
	return nil
}
func (e echoHandler) WithAttrs([]slog.Attr) slog.Handler { return e }
func (e echoHandler) WithGroup(string) slog.Handler      { return e }

// TestLoggingNeverHoldsTheHub: the saver and restore log outside the hub's lock, so a log line that comes back to the
// hub (app logs over OTLP) can't deadlock it.
func TestLoggingNeverHoldsTheHub(t *testing.T) {
	ctx := context.Background()
	f := &failingLive{Live: memLive(t), fail: true}
	clk := clock.NewManual(t0)
	var h *Hub
	cfg, _ := config.Parse([]byte(testConfig))
	h = New(Options{
		Config: cfg, Registry: backend.NewRegistry(cfg), Clock: clk, Store: f, Log: slog.New(echoHandler{&h}),
		Runtime: func() RuntimeView { return RuntimeView{} },
	})
	done := make(chan struct{})
	go func() {
		traffic(h, clk, "agent")
		_ = h.Save(ctx) // fails: logs a warning
		f.mu.Lock()
		f.fail = false
		f.mu.Unlock()
		_ = h.Save(ctx) // recovers: logs a notice
		var h2 *Hub
		h2 = New(Options{
			Config: cfg, Registry: backend.NewRegistry(cfg), Clock: clk, Store: f, Log: slog.New(echoHandler{&h2}),
			Runtime: func() RuntimeView { return RuntimeView{} },
		})
		_ = h2.Restore(ctx) // logs what it restored
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub deadlocked on a log line")
	}
}

// TestSavedFormatV1Loads keeps the saved documents' format 1 loading: testdata/saved-v1.json holds a request, a
// group's totals and a slot as format 1 wrote them (go test ./internal/live -update rewrites it). A change to the wire
// types that would lose what's in it needs a new format, a migration and a conversion.
func TestSavedFormatV1Loads(t *testing.T) {
	ctx := context.Background()
	ended := t0.Add(-time.Minute)
	type saved struct {
		Request, Group, Slot json.RawMessage
	}
	if *update {
		u := Tokens{Input: 100, Output: 20}
		v := RequestView{
			ID: "41", Arrived: ended.Add(-time.Second), API: "openai_chat_completions", Client: "agent",
			ClientAddress: "192.0.2.10", Model: "chat", Alias: "chat", Backend: "ollama", BackendModel: "gemma4:e2b", Stream: true,
			Phase: "done", Attempts: 1, Status: 200, Outcome: "ok", Chunks: 3, Duration: 1, Usage: &u,
			Cost: &Cost{Amount: 0.25, Currency: "USD", Source: "local"}, TraceID: "0af7651916cd43dd8448eb211c80319c", Ended: &ended,
		}
		tot := newTotals()
		tot.Requests, tot.Outcomes["ok"], tot.Tokens = 1, 1, u
		b, _ := json.MarshalIndent(saved{
			Request: mustJSON(savedRequest{V: docVersion, R: v}), Group: mustJSON(savedGroup{V: docVersion, T: tot}),
			Slot: mustJSON(savedSlot{V: docVersion, S: Slot{At: ended.Truncate(time.Second), Requests: 1, Output: 20}}),
		}, "", "  ")
		if err := os.WriteFile("testdata/saved-v1.json", append(b, '\n'), 0o644); err != nil { //nolint:gosec // test data
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("testdata/saved-v1.json")
	if err != nil {
		t.Fatalf("%v: run go test ./internal/live -update", err)
	}
	var s saved
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	l := memLive(t)
	if err := l.Save(ctx, "default", store.LiveBatch{
		Meta:     store.LiveMeta{Since: t0.Add(-time.Hour), NextID: 42, Resolution: time.Second, SavedAt: ended},
		Requests: []store.LiveRecord{{ID: 41, Ended: ended, Doc: s.Request}},
		Groups:   []store.LiveGroup{{Kind: kindGlobal, Doc: s.Group}},
		Slots:    []store.LiveSlot{{Kind: kindGlobal, At: ended.Truncate(time.Second), Doc: s.Slot}},
	}); err != nil {
		t.Fatal(err)
	}
	h, obs := keptHub(t, clock.NewManual(t0), l, nil)
	if err := h.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	r := h.recentNewest()
	if len(r) != 1 || r[0].ID != "41" || r[0].Client != "agent" || r[0].Usage == nil || r[0].Usage.Output != 20 || r[0].Cost == nil ||
		r[0].Cost.Amount != 0.25 || r[0].TraceID == "" || r[0].Alias != "chat" {
		t.Errorf("the format 1 request came back as %+v", r)
	}
	if tot := h.Totals(); tot.Requests != 1 || tot.Tokens.Output != 20 {
		t.Errorf("the format 1 totals came back as %+v", tot)
	}
	if obs.get("slots/restored") != 1 {
		t.Errorf("the format 1 slot: %v", obs.restored)
	}
}

func TestSetClientsFollowsEdits(t *testing.T) {
	f := newHub(t)
	_, sub := f.hub.Subscribe()
	f.hub.SetClients([]ClientView{{Name: "agent", Source: "file", Enabled: true}, {Name: "ci", Source: "store", Enabled: true}})
	f.hub.Frame(false)
	ev := decode[ClientsEvent](t, next(t, sub)["clients"])
	if len(ev.Clients) != 2 || ev.Clients[1].Source != "store" {
		t.Errorf("clients event %+v", ev)
	}
	if f.hub.clients["ci"] == nil || f.hub.clients["restricted"] != nil {
		t.Errorf("groups follow the clients: %v", f.hub.clients)
	}
}

func TestResetSendsEveryPageAFreshSnapshot(t *testing.T) {
	ctx := context.Background()
	l := memLive(t)
	clk := clock.NewManual(t0)
	h, _ := keptHub(t, clk, l, nil)
	traffic(h, clk, "agent")
	if err := h.Save(ctx); err != nil {
		t.Fatal(err)
	}
	_, sub := h.Subscribe()
	clk.Advance(time.Minute)
	if err := h.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	h.Frame(false)
	ev := events(t, <-sub.Frames())
	snap := decode[Snapshot](t, ev["snapshot"])
	if len(snap.Recent) != 0 || !snap.Server.Since.Equal(clk.Now()) || snap.Server.Restored != nil {
		t.Errorf("after a reset: recent %d, since %v", len(snap.Recent), snap.Server.Since)
	}
	if h.Totals().Requests != 0 {
		t.Errorf("totals after a reset: %+v", h.Totals())
	}
	if st, _ := l.Load(ctx, "default", store.LiveQuery{Requests: 10}); st.Found {
		t.Error("the kept view outlived the reset")
	}
}
