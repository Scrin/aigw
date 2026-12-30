package live

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/spend"
	"github.com/Scrin/aigw/internal/sse"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// t0 is the test's epoch, on a slot boundary.
var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

const testConfig = `
clients:
  - { name: agent, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"], limits: { spending: { daily: { EUR: 1, USD: 1.2 }, monthly: { EUR: 20, USD: 24 } } } }
  - { name: restricted, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000ab"], backends: [ollama], capture_content: SPAN_ONLY, models: { exclude: ["ollama/bge-m3*"] } }
metrics: { auth: none }
backends:
  - name: ollama
    apis: { openai: { base_url: "http://ollama.example.com:11434/v1" } }
    discovery: { enabled: false, models: [gemma4:e2b, bge-m3:567m], include: ["gemma4:*", "bge-m3:*"] }
  - name: vllm
    apis: { openai: { base_url: "https://vllm.example.com/v1" } }
    discovery: { enabled: false, unknown_models: forward, exclude: ["*-base"] }
aliases:
  - { name: chat, target: ollama/gemma4:e2b }
ui:
  links: { trace: "https://grafana.example.com/explore?trace={trace_id}&from={start_ms}&to={end_ms}" }
  recent_requests: 3
  history: { window: 1m, resolution: 1s }
  stream: { buffer: 2 }
`

type hubFixture struct {
	t   *testing.T
	clk *clock.Manual
	hub *Hub
	obs *uiRecorder
}

type uiRecorder struct {
	observe.Nop
	mu     sync.Mutex
	recent int
	frames int
}

func (r *uiRecorder) UIRecentRequests(n int) { r.mu.Lock(); r.recent = n; r.mu.Unlock() }
func (r *uiRecorder) UIFrame(time.Duration)  { r.mu.Lock(); r.frames++; r.mu.Unlock() }

func newHub(t *testing.T) *hubFixture { return newHubWith(t, nil) }

// newHubWith is newHub with its options changed by mutate.
func newHubWith(t *testing.T, mutate func(*Options)) *hubFixture {
	t.Helper()
	cfg, err := config.Parse([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	f := &hubFixture{t: t, clk: clock.NewManual(t0), obs: &uiRecorder{}}
	o := Options{
		Config: cfg, Registry: backend.NewRegistry(cfg), Clock: f.clk, Observer: f.obs, Version: "1.2.3", GoVersion: "go1.27.4",
		Relaxations: []Relaxation{{Setting: "metrics_auth_none", What: "/metrics is open: metrics.auth is none"}},
		Runtime:     func() RuntimeView { return RuntimeView{Goroutines: 42, HeapBytes: 8 << 20, GCCycles: 7} },
	}
	if mutate != nil {
		mutate(&o)
	}
	f.hub = New(o)
	f.hub.Ready(true)
	return f
}

// events splits a frame into its events' names and data.
func events(t *testing.T, f Frame) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	r := sse.NewReader(bytes.NewReader(f.Data))
	for {
		ev, err := r.Next()
		if err != nil {
			break
		}
		if _, dup := out[ev.Name]; dup {
			t.Fatalf("event %s twice in one frame", ev.Name)
		}
		out[ev.Name] = ev.Data
	}
	if len(out) != len(f.Events) {
		t.Fatalf("frame has %d events, says %d", len(out), len(f.Events))
	}
	return out
}

func decode[T any](t *testing.T, b json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return v
}

// next is the next frame a subscription got, or fails.
func next(t *testing.T, s *Sub) map[string]json.RawMessage {
	t.Helper()
	select {
	case f := <-s.Frames():
		return events(t, f)
	default:
		t.Fatal("no frame")
		return nil
	}
}

func noFrame(t *testing.T, s *Sub) {
	t.Helper()
	select {
	case f := <-s.Frames():
		t.Fatalf("an unexpected frame: %s", f.Data)
	default:
	}
}

// chat runs a streamed chat call through the hub: three chunks, usage, ok.
func (f *hubFixture) chat(client, model string) observe.Call {
	c := f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), API: "openai_chat_completions", Client: client, ClientAddress: "192.0.2.10", UserAgent: "test/1", TraceID: "0af7651916cd43dd8448eb211c80319c"})
	c.Routed(observe.CallRoute{Model: model, Stream: true, Backend: "ollama", BackendModel: "gemma4:e2b", ModelLabel: "gemma4:e2b"})
	c.Attempt(1)
	return c
}

func finish(c observe.Call, d time.Duration) {
	u := observe.Usage{Input: 100, Output: 20, CacheRead: 40, Reasoning: 5}
	c.Finished(observe.CallEnd{
		Labels:  observe.GenAILabels{Backend: "ollama", Model: "gemma4:e2b", Client: "agent"},
		Outcome: "ok", Status: 200, Attempts: 1, Duration: d, TimeToFirstChunk: d / 4, Usage: &u,
		Cost: &observe.CallCost{Amount: 0.002, Currency: "USD", Source: "local"}, FinishReasons: []string{"stop"}, ResponseModel: "gemma4:e2b",
	})
}

func TestARequestsWay(t *testing.T) {
	f := newHub(t)
	_, sub := f.hub.Subscribe()
	c := f.chat("agent", "ollama/gemma4:e2b")
	f.hub.Frame(false)
	ev := next(t, sub)
	req := decode[RequestsEvent](t, ev["requests"])
	if len(req.Upsert) != 1 || req.Upsert[0].Phase != "upstream" || req.Upsert[0].Backend != "ollama" || req.Upsert[0].Attempts != 1 || req.Upsert[0].ID != "1" {
		t.Fatalf("after the first attempt: %+v", req)
	}
	c.Retrying("status_503", 2*time.Second)
	f.hub.Frame(false)
	if v := decode[RequestsEvent](t, next(t, sub)["requests"]).Upsert[0]; v.Phase != "retry_wait" || v.RetryUntil == nil || len(v.Retries) != 1 || v.Retries[0].Wait != 2 {
		t.Errorf("retrying: %+v", v)
	}
	c.Attempt(2)
	c.Responding(200)
	f.clk.Advance(300 * time.Millisecond)
	for range 3 {
		c.Chunk()
	}
	f.hub.Frame(false)
	ev = next(t, sub)
	req = decode[RequestsEvent](t, ev["requests"])
	if len(req.Upsert) != 1 || req.Upsert[0].Phase != "streaming" || req.Upsert[0].Chunks != 3 || req.Upsert[0].FirstChunk == nil {
		t.Errorf("streaming: %+v", req)
	}
	c.Chunk()
	f.hub.Frame(false)
	req = decode[RequestsEvent](t, next(t, sub)["requests"])
	if len(req.Upsert) != 0 || len(req.Progress) != 1 || req.Progress[0].Chunks != 4 {
		t.Errorf("more chunks alone are progress: %+v", req)
	}
	f.hub.Frame(false)
	noFrame(t, sub) // nothing changed
	finish(c, 2*time.Second)
	f.hub.Frame(false)
	req = decode[RequestsEvent](t, next(t, sub)["requests"])
	if len(req.Ended) != 1 || req.Ended[0].Phase != "done" || req.Ended[0].Usage.Output != 20 || req.Ended[0].Cost.Amount != 0.002 || req.Ended[0].Duration != 2 || req.Ended[0].Chunks != 4 {
		t.Errorf("ended: %+v", req)
	}
	g := f.hub.global.t
	if g.Requests != 1 || g.Outcomes["ok"] != 1 || g.Tokens.Input != 100 || g.Chunks != 4 || g.Cost["USD"] != 0.002 || g.TTFCCount != 1 {
		t.Errorf("totals: %+v", g)
	}
	if m := f.hub.models["ollama/gemma4:e2b"]; m == nil || m.t.Requests != 1 {
		t.Errorf("the model's totals: %+v", m)
	}
}

func TestRejectionsAndTheRecentRing(t *testing.T) {
	f := newHub(t)
	for i := range 4 {
		c := f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), API: "openai_chat_completions", Client: "agent"})
		c.Routed(observe.CallRoute{Model: "nope/m"})
		c.Rejected("unknown_backend", 404)
		f.clk.Advance(time.Second)
		_ = i
	}
	if n := len(f.hub.recent); n != 3 {
		t.Errorf("%d recent, want ui.recent_requests (3)", n)
	}
	got := f.hub.recentNewest()
	if got[0].ID != "4" || got[2].ID != "2" || got[0].Phase != "rejected" || got[0].Outcome != "unknown_backend" {
		t.Errorf("recent, newest first: %+v", got)
	}
	if f.obs.recent != 3 || f.hub.global.t.Rejected["unknown_backend"] != 4 || f.hub.clients["agent"].t.Rejected["unknown_backend"] != 4 {
		t.Errorf("gauge %d, totals %+v", f.obs.recent, f.hub.global.t.Rejected)
	}
}

func TestForwardedModelsShareOther(t *testing.T) {
	f := newHub(t)
	for _, name := range []string{"made-up-1", "made-up-2"} {
		c := f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), API: "openai_chat_completions", Client: "agent"})
		c.Routed(observe.CallRoute{Model: "vllm/" + name, Backend: "vllm", BackendModel: name, ModelLabel: "other"})
		c.Finished(observe.CallEnd{Labels: observe.GenAILabels{Backend: "vllm", Model: "other"}, Outcome: "ok"})
	}
	if len(f.hub.models) != 1 || f.hub.models["vllm/other"].t.Requests != 2 {
		t.Errorf("models: %v", f.hub.models)
	}
	if v := f.hub.recentNewest()[0]; v.BackendModel != "made-up-2" {
		t.Errorf("the record keeps the name as sent: %+v", v)
	}
}

func TestSlotsRatesAndLatency(t *testing.T) {
	f := newHub(t)
	_, sub := f.hub.Subscribe()
	var st StatsEvent
	// A call ends in each of the first 10 seconds, the last 5 of them with an error.
	for i := range 10 {
		c := f.chat("agent", "chat")
		if i < 5 {
			finish(c, time.Duration(i+1)*time.Second)
		} else {
			c.Finished(observe.CallEnd{Labels: observe.GenAILabels{Backend: "ollama", Model: "gemma4:e2b"}, Outcome: "timeout", Duration: time.Second})
		}
		f.clk.Advance(time.Second)
		f.hub.Frame(true)
		st = decode[StatsEvent](t, next(t, sub)["stats"])
	}
	if len(st.Slots.Global) != 1 || st.Slots.Global[0].At != t0.Add(9*time.Second) || st.Slots.Global[0].Errors != 1 {
		t.Fatalf("the last stats event's slot: %+v", st.Slots.Global)
	}
	g := decode[GroupView](t, f.hub.groupsNow(f.clk.Now()).global)
	if g.Rates.S10.Requests != 1 || g.Rates.S10.Errors != 0.5 || g.Rates.S10.Output != 10 || g.Rates.S10.Input != 50 {
		t.Errorf("10 s rates: %+v", g.Rates.S10)
	}
	if g.Rates.M1.Requests != 10.0/60 {
		t.Errorf("1 m rate: %v", g.Rates.M1.Requests)
	}
	// The recent ring keeps 3, so latency covers the last three calls (2 timeouts of 1 s, and none ok).
	if g.Latency == nil || g.Latency.Duration1m.N != 3 || g.Latency.Duration1m.P50 != 1 {
		t.Errorf("latency: %+v", g.Latency)
	}
	// History: the window (1m) of slots before the current one, the 10 that had calls among them.
	h := f.hub.history(f.clk.Now().Add(-time.Minute), f.clk.Now().Truncate(time.Second))
	if len(h.Global) != 60 || h.Global[59].Requests != 1 || h.Global[0].Requests != 0 {
		t.Errorf("history: %d slots, last %+v", len(h.Global), h.Global[len(h.Global)-1])
	}
	// A delayed tick sends every slot it missed.
	f.clk.Advance(3 * time.Second)
	f.hub.Frame(true)
	st = decode[StatsEvent](t, next(t, sub)["stats"])
	if len(st.Slots.Global) != 3 || len(st.Slots.Backends["vllm"]) != 3 {
		t.Errorf("after three slots: %+v", st.Slots)
	}
}

func TestStatsSendOnlyWhatChanged(t *testing.T) {
	f := newHub(t)
	_, sub := f.hub.Subscribe()
	f.clk.Advance(time.Second)
	f.hub.Frame(true)
	st := decode[StatsEvent](t, next(t, sub)["stats"])
	if st.Groups.Global != nil || len(st.Groups.Clients) != 0 {
		t.Errorf("nothing happened, yet groups were sent: %+v", st.Groups)
	}
	finish(f.chat("agent", "chat"), time.Second)
	f.clk.Advance(time.Second)
	f.hub.Frame(true)
	ev := next(t, sub)
	st = decode[StatsEvent](t, ev["stats"])
	if st.Groups.Global == nil || st.Groups.Clients["agent"] == nil || st.Groups.Clients["restricted"] != nil || st.Groups.Aliases["chat"] != nil {
		t.Errorf("groups sent: %+v", st.Groups)
	}
}

// TestSpendingFollowsTheClock: a client's use of its limits goes to the pages when only the time has changed it, as at
// midnight, and not otherwise.
func TestSpendingFollowsTheClock(t *testing.T) {
	f := newHub(t)
	used := 1.0
	f.hub.SetSpending(func(client string) []spend.Use {
		if client != "agent" {
			return nil
		}
		return []spend.Use{{Window: "daily", Used: used}}
	})
	snap, sub := f.hub.Subscribe()
	first := decode[Snapshot](t, events(t, snap)["snapshot"])
	if g := decode[GroupView](t, first.Groups.Clients["agent"]); len(g.Spending) != 1 || g.Spending[0].Used != 1 || g.Spending[0].CountedSince != nil {
		t.Errorf("the snapshot's spending: %+v", g.Spending)
	}
	if g := decode[GroupView](t, first.Groups.Clients["restricted"]); g.Spending != nil {
		t.Errorf("a client without a limit: %+v", g.Spending)
	}
	f.clk.Advance(time.Second)
	f.hub.Frame(true)
	if st := decode[StatsEvent](t, next(t, sub)["stats"]); len(st.Groups.Clients) != 0 {
		t.Errorf("sent with nothing changed: %v", st.Groups.Clients)
	}
	used = 0
	f.clk.Advance(time.Second)
	f.hub.Frame(true)
	st := decode[StatsEvent](t, next(t, sub)["stats"])
	if g := decode[GroupView](t, st.Groups.Clients["agent"]); len(st.Groups.Clients) != 1 || g.Spending[0].Used != 0 {
		t.Errorf("after the reset: %v", st.Groups.Clients)
	}
}

func TestSubscribersGetASnapshotThenEveryFrame(t *testing.T) {
	f := newHub(t)
	finish(f.chat("agent", "chat"), time.Second)
	running := f.chat("agent", "chat")
	running.Responding(200)
	running.Chunk()
	f.hub.Frame(true) // nobody listens: nothing is sent
	if f.hub.seq != 0 || f.obs.frames != 0 {
		t.Errorf("frames without streams: seq %d, frames %d", f.hub.seq, f.obs.frames)
	}
	snap, sub := f.hub.Subscribe()
	s := decode[Snapshot](t, events(t, snap)["snapshot"])
	if s.Seq != 0 || len(s.Active) != 1 || s.Active[0].Chunks != 1 || len(s.Recent) != 1 || s.Groups.Global == nil || len(s.Groups.Clients) != 2 {
		t.Fatalf("snapshot: %+v", s)
	}
	running.Chunk()
	f.hub.Frame(false)
	if req := decode[RequestsEvent](t, next(t, sub)["requests"]); req.Seq != 1 || req.Progress[0].Chunks != 2 {
		t.Errorf("the frame after the snapshot: %+v", req)
	}
	// A second stream gets the groups the first has, so the stats that follow apply to both.
	snap2, sub2 := f.hub.Subscribe()
	s2 := decode[Snapshot](t, events(t, snap2)["snapshot"])
	if s2.Seq != 1 || !bytes.Equal(s2.Groups.Global, s.Groups.Global) {
		t.Errorf("the second snapshot: seq %d", s2.Seq)
	}
	f.hub.Unsubscribe(sub)
	running.Chunk()
	f.hub.Frame(false)
	next(t, sub2)
	noFrame(t, sub)
}

func TestASlowStreamIsDropped(t *testing.T) {
	f := newHub(t) // ui.stream.buffer: 2
	_, slow := f.hub.Subscribe()
	_, fast := f.hub.Subscribe()
	c := f.chat("agent", "chat")
	for range 3 {
		c.Chunk()
		f.hub.Frame(false)
		next(t, fast)
	}
	select {
	case <-slow.Gone():
	default:
		t.Fatal("a stream three frames behind with a buffer of two wasn't dropped")
	}
	c.Chunk()
	f.hub.Frame(false)
	next(t, fast) // the others carry on
}

func TestServerBackendAndAliasEvents(t *testing.T) {
	f := newHub(t)
	_, sub := f.hub.Subscribe()
	f.hub.DiscoveryPoll("vllm", "connect_error", 150*time.Millisecond)
	f.hub.AliasTarget("chat", "ollama", true)
	f.hub.ShuttingDown(true)
	f.hub.Frame(false)
	ev := next(t, sub)
	be := decode[BackendsEvent](t, ev["backends"])
	al := decode[AliasesEvent](t, ev["aliases"])
	srv := decode[ServerEvent](t, ev["server"])
	if len(be.Backends) != 1 || be.Backends[0].Name != "vllm" || be.Backends[0].LastPoll.Outcome != "connect_error" || !be.Backends[0].ForwardUnknown {
		t.Errorf("backends: %+v", be)
	}
	if len(al.Aliases) != 1 || !al.Aliases[0].Available || !srv.ShuttingDown || !srv.Ready {
		t.Errorf("aliases %+v, server %+v", al, srv)
	}
	f.hub.AliasTarget("chat", "ollama", true) // no change, no event
	f.hub.Ready(true)
	f.hub.Frame(false)
	noFrame(t, sub)
}

func TestStore(t *testing.T) {
	f := newHub(t)
	if in := f.hub.internals(); in.Store != nil || f.hub.serverView().Store != nil {
		t.Error("store figures without a store")
	}
	f.hub.StoreOpened("sqlite", 1)
	_, sub := f.hub.Subscribe()
	f.hub.StoreOperation("ping", "ok", time.Millisecond)
	f.hub.StorePinged(f.clk.Now(), 4096)
	f.hub.StoreRefused("metrics")
	f.hub.StoreState(observe.StoreState{Since: f.clk.Now(), Err: "disk full"})
	f.hub.Frame(false)
	srv := decode[ServerEvent](t, next(t, sub)["server"])
	if srv.Store == nil || srv.Store.Up || srv.Store.Error != "disk full" || srv.Store.Driver != "sqlite" {
		t.Errorf("server event: %+v", srv.Store)
	}
	in := f.hub.internals()
	if st := in.Store; st == nil || st.Operations["ping"]["ok"] != 1 || st.Refused["metrics"] != 1 || *st.Size != 4096 || st.LastPing == nil {
		t.Errorf("store figures: %+v", in.Store)
	}
}

func TestInternals(t *testing.T) {
	f := newHub(t)
	f.hub.AuthAttempt("api", "bearer", "ok")
	f.hub.AuthAttempt("ui", "basic", "wrong_secret")
	f.hub.AuthCacheEntries(3)
	f.hub.PasswordChecksWaiting(2)
	f.hub.TelemetryExport("traces", "error", 5, time.Second)
	f.hub.TelemetryDropped("logs", 4)
	f.hub.TelemetryQueue("traces", 9)
	f.hub.HTTPActive("/v1/chat/completions", 1)
	f.hub.UpstreamAttempt("ollama", "status_503")
	f.hub.UpstreamRetry("ollama", "status_503", time.Second)
	in := f.hub.internals()
	if in.Auth["ui"]["wrong_secret"] != 1 || in.AuthCache != 3 || in.PWWaiting != 2 || in.Telemetry["traces"].Errors != 1 ||
		in.Telemetry["logs"].Dropped != 4 || in.Telemetry["traces"].Queue != 9 || in.HTTPActive["/v1/chat/completions"] != 1 || in.Runtime.Goroutines != 42 {
		t.Errorf("internals: %+v", in)
	}
	b := f.hub.backends["ollama"].t
	if b.Attempts["status_503"] != 1 || b.Retries["status_503"] != 1 {
		t.Errorf("upstream: %+v", b)
	}
}

// TestConcurrentCallsAndStreams runs calls, frames and subscriptions at once, for the race detector.
func TestConcurrentCallsAndStreams(t *testing.T) {
	cfg, _ := config.Parse([]byte(testConfig))
	h := New(Options{Config: cfg, Registry: backend.NewRegistry(cfg)})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			for i := 0; i < 200; i++ {
				c := h.CallStarted(observe.CallStart{Arrived: time.Now(), Client: "agent"})
				c.Routed(observe.CallRoute{Backend: "ollama", BackendModel: "gemma4:e2b", ModelLabel: "gemma4:e2b", Stream: true})
				c.Attempt(1)
				c.Responding(200)
				for range 5 {
					c.Chunk()
				}
				c.Finished(observe.CallEnd{Labels: observe.GenAILabels{Backend: "ollama", Model: "gemma4:e2b"}, Outcome: "ok"})
			}
		})
	}
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				h.Frame(true)
			}
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				_, s := h.Subscribe()
				for range 3 {
					select {
					case <-s.Frames():
					case <-time.After(time.Millisecond):
					}
				}
				h.Unsubscribe(s)
			}
		}
	})
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()
	h.Frame(true)
	if h.global.t.Chunks != h.global.t.Requests*5 {
		t.Errorf("chunks %d for %d requests of 5", h.global.t.Chunks, h.global.t.Requests)
	}
}

// TestGolden keeps the wire format in testdata, where the web UI's tests read it: run with -update after changing it,
// and update web/src/api/types.ts and the views to match.
func TestGolden(t *testing.T) {
	f := newHubWith(t, func(o *Options) { o.Store = memLive(t) })
	if err := f.hub.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.hub.StoreOpened("sqlite", 2)
	f.hub.StoreOperation("open", "ok", 3*time.Millisecond)
	f.hub.StoreOperation("migrate", "ok", time.Millisecond)
	f.hub.StoreOperation("ping", "ok", time.Millisecond)
	f.hub.StorePinged(f.clk.Now(), 20480)
	f.hub.AliasTarget("chat", "ollama", true)
	f.hub.DiscoveryPoll("ollama", "ok", 12*time.Millisecond)
	f.hub.AuthAttempt("api", "bearer", "ok")
	f.hub.UpstreamAttempt("ollama", "ok")
	f.hub.TelemetryExport("traces", "ok", 10, time.Second)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	used := 0.75
	f.hub.SetSpending(func(client string) []spend.Use {
		if client != "agent" {
			return nil
		}
		return []spend.Use{
			{Window: "daily", Used: used, Spent: map[string]float64{"EUR": 0.5, "USD": 0.3}, Uncounted: 3, Began: day, Resets: day.AddDate(0, 0, 1)},
			{
				Window: "monthly", Used: 1.04, Spent: map[string]float64{"EUR": 20.8}, Began: day.AddDate(0, 0, -8), Resets: day.AddDate(0, 0, 23),
				CountedSince: day.Add(-15 * time.Hour),
			},
		}
	})
	done := f.chat("agent", "chat")
	done.Responding(200)
	f.clk.Advance(250 * time.Millisecond)
	done.Chunk()
	f.clk.Advance(time.Second)
	finish(done, 1250*time.Millisecond)
	rejected := f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), API: "openai_embeddings", Client: "restricted", ClientAddress: "192.0.2.11"})
	rejected.Routed(observe.CallRoute{Model: "vllm/Qwen/Qwen3-Embedding"})
	rejected.Rejected("backend_not_allowed", 404)
	f.clk.Advance(time.Second)
	f.hub.Frame(true)
	if err := f.hub.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap, sub := f.hub.Subscribe()
	running := f.chat("restricted", "ollama/gemma4:e2b")
	running.Responding(200)
	f.clk.Advance(400 * time.Millisecond)
	running.Chunk()
	running.Chunk()
	f.clk.Advance(600 * time.Millisecond)
	used = 0
	f.hub.Frame(true)
	ev := next(t, sub)
	golden(t, "snapshot.json", events(t, snap)["snapshot"])
	golden(t, "requests.json", ev["requests"])
	golden(t, "stats.json", ev["stats"])
	f.hub.DiscoveryPoll("ollama", "timeout", 10*time.Second)
	f.hub.AliasTarget("chat", "ollama", false)
	f.hub.StoreOperation("ping", "error", time.Millisecond)
	f.hub.StoreState(observe.StoreState{Since: f.clk.Now(), Err: "aigw's store is unavailable: writing to /var/lib/aigw/aigw.db: disk full"})
	f.hub.Ready(false)
	f.hub.StoreRefused("api")
	f.hub.ShuttingDown(true)
	f.hub.SetClients([]ClientView{
		FileClientView(f.hub.cfg.Clients[0]),
		{Name: "restricted", Backends: []string{"ollama"}, Models: &ModelsView{Exclude: []string{"ollama/bge-m3*"}}, CaptureContent: "SPAN_ONLY", Source: "file", Enabled: true},
		{
			Name: "ci", Backends: []string{"ollama"}, Models: &ModelsView{Include: []string{"ollama/gemma*", "vllm/qwen3*"}, Exclude: []string{"*/*-base"}},
			CaptureContent: "inherit", Source: "store", Enabled: false, Description: "the CI pipeline",
			Limits: &config.ClientLimits{Spending: &config.SpendingLimits{Weekly: config.Amounts{"EUR": 5}}},
		},
		{Name: "old", CaptureContent: "inherit", Source: "store", Enabled: true, HeldBack: "invalid"},
	})
	f.hub.Frame(false)
	ev = next(t, sub)
	golden(t, "backends.json", ev["backends"])
	golden(t, "aliases.json", ev["aliases"])
	golden(t, "server.json", ev["server"])
	golden(t, "clients.json", ev["clients"])
}

func golden(t *testing.T, name string, got json.RawMessage) {
	t.Helper()
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, got, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil { //nolint:gosec // test data for anyone to read
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run go test ./internal/live -update", err)
	}
	if !bytes.Equal(want, pretty.Bytes()) {
		t.Errorf("%s changed: run go test ./internal/live -update, and update web/src/api/types.ts to match\n%s", name,
			firstDiff(string(want), pretty.String()))
	}
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(al), len(bl)) {
		if al[i] != bl[i] {
			return "line " + strconv.Itoa(i+1) + ": want " + al[i] + "\n         got  " + bl[i]
		}
	}
	return "lengths differ"
}

// TestRunPacesFrames: Run sends changes at most every ui.stream.interval, however fast they come, and the stats once
// a slot.
func TestRunPacesFrames(t *testing.T) {
	cfg, err := config.Parse([]byte(testConfig + "  # paced\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.UI.Stream.Interval = config.Duration(100 * time.Millisecond)
	cfg.UI.Stream.Buffer = 100
	cfg.UI.History = config.UIHistory{Window: config.Duration(10 * time.Second), Resolution: config.Duration(200 * time.Millisecond)}
	h := New(Options{Config: cfg, Registry: backend.NewRegistry(cfg)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)
	_, sub := h.Subscribe()
	c := h.CallStarted(observe.CallStart{Arrived: time.Now(), Client: "agent"})
	start := time.Now()
	for time.Since(start) < 450*time.Millisecond {
		c.Chunk()
		time.Sleep(time.Millisecond)
	}
	cancel()
	requests, stats := 0, 0
	for {
		select {
		case f := <-sub.Frames():
			for _, e := range f.Events {
				switch e.Name {
				case "requests":
					requests++
				case "stats":
					stats++
				}
			}
			continue
		default:
		}
		break
	}
	// Some 450 chunks in 450 ms: one frame per 100 ms at most (plus the stats ticks, which carry changes too), not
	// one per chunk.
	if requests < 2 || requests > 9 {
		t.Errorf("%d frames with requests in 450ms at a 100ms interval", requests)
	}
	if stats < 1 || stats > 3 {
		t.Errorf("%d stats events in 450ms with 200ms slots", stats)
	}
}
