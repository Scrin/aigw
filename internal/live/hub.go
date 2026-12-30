// Package live is the web UI's live view of aigw: the requests in flight and those just finished, totals since aigw
// started, a short history of slots for charts and rates, and aigw's own internals. The core reports to it through
// internal/observe (a Tee beside the metrics, and the Calls tracker), so it knows nothing of HTTP or APIs. It turns
// changes into frames of server-sent events, encoded once for every stream: a stream subscribes, gets a snapshot,
// then every frame after it; one that falls behind is dropped, and the gateway never waits for it.
package live

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	rtmetrics "runtime/metrics"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/spend"
	"github.com/Scrin/aigw/internal/sse"
	"github.com/Scrin/aigw/internal/store"
)

// Clients, models and aliases keep their rates in coarser slots than the history's: ten seconds, five minutes' worth,
// which their 1 m and 5 m rates need, at a size that stays small with hundreds of models.
const (
	coarseStep  = 10 * time.Second
	coarseSlots = 31
)

// The rate windows the UI shows.
var rateWindows = [3]time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

// Options are what the hub needs.
type Options struct {
	Config   *config.Config
	Registry *backend.Registry
	Clock    clock.Clock
	// Observer is told about the hub's own work: frames built, and the requests it keeps.
	Observer observe.UI
	// Version, GoVersion and Relaxations are what the snapshot says about aigw itself.
	Version, GoVersion string
	Relaxations        []Relaxation
	// Runtime reads Go's runtime figures; nil reads the real ones.
	Runtime func() RuntimeView
	// Store keeps the live view across restarts (store.live); nil keeps nothing.
	Store store.Live
	Log   *slog.Logger
}

// Hub is the live view. It implements observe.All (through a Tee beside the metrics) and observe.Calls.
type Hub struct {
	observe.Nop
	o       Options
	cfg     *config.Config
	clk     clock.Clock
	obs     observe.UI
	log     *slog.Logger
	epoch   time.Time
	res     time.Duration
	runtime func() RuntimeView
	wake    chan struct{}

	// bmu orders frames and subscriptions: a stream gets a snapshot, then every frame built after it, and nothing
	// twice. It's held while a frame is encoded and sent, never by the gateway.
	bmu      sync.Mutex
	subs     map[*Sub]struct{}
	seq      uint64
	cache    groupCache // the groups as last sent, which every stream has
	cacheOK  bool
	lastSlot time.Time // the last slot a stats event carried

	// mu guards the state the core updates. It's held briefly, never while encoding or sending.
	mu         sync.Mutex
	nextID     uint64
	active     map[*record]struct{}
	ended      []*record
	recent     []RequestView // a ring of ui.recent_requests: recentAt is where the next goes
	recentAt   int
	global     *group
	backends   map[string]*group
	clients    map[string]*group
	models     map[string]*group
	aliases    map[string]*group
	auth       map[string]map[string]int64
	authCache  int
	pwWaiting  int
	telemetry  map[string]*TelemetryView
	httpActive map[string]int
	polls      map[string]*PollView
	aliasOn    map[string]bool
	ready      bool
	stopping   bool
	store      *StoreView
	storeStats *StoreStats

	// The kept view (store.live): when the totals began, what startup restored, the finished requests waiting for
	// the next save, and the saver's state. saveMu keeps to one save at a time.
	saveMu     sync.Mutex
	since      time.Time
	restored   *RestoredView
	pending    []RequestView
	persist    persistState
	dirtyBE    map[string]bool
	dirtyAlias map[string]bool
	dirtySrv   bool
	// clientList is every client once SetClients has given them; dirtyClients sends it.
	clientList   []ClientView
	dirtyClients bool
	// spending is how much of each of a client's spending limits is used; nil when nothing counts it.
	spending func(client string) []spend.Use
	// resnap sends every stream a fresh snapshot in the next frame: after a reset, nothing short of one will do.
	resnap bool
}

var (
	_ observe.All   = (*Hub)(nil)
	_ observe.Calls = (*Hub)(nil)
)

// group is the figures of the gateway, a backend, a client, a model or an alias.
type group struct {
	t    Totals
	ring *ring
	// fine marks the gateway and backends: history at the resolution, and latency.
	fine bool
	// dirty marks totals changed since the last save of the kept view.
	dirty bool
}

func newTotals() Totals {
	return Totals{Outcomes: map[string]int64{}, Rejected: map[string]int64{}, Cost: map[string]float64{}}
}

// New builds the hub. Its clock's now is aigw's epoch.
func New(o Options) *Hub {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	if o.Runtime == nil {
		o.Runtime = readRuntime
	}
	ui := o.Config.UI
	h := &Hub{
		o: o, cfg: o.Config, clk: o.Clock, obs: o.Observer, log: logging.Or(o.Log), epoch: o.Clock.Now(),
		res: ui.History.Resolution.D(), runtime: o.Runtime, wake: make(chan struct{}, 1),
		subs: map[*Sub]struct{}{}, active: map[*record]struct{}{},
		backends: map[string]*group{}, clients: map[string]*group{}, models: map[string]*group{}, aliases: map[string]*group{},
		auth: map[string]map[string]int64{}, telemetry: map[string]*TelemetryView{}, httpActive: map[string]int{},
		polls: map[string]*PollView{}, aliasOn: map[string]bool{}, dirtyBE: map[string]bool{}, dirtyAlias: map[string]bool{},
	}
	h.global = h.newGroup(true)
	for _, b := range o.Config.Backends {
		h.backends[b.Name] = h.newGroup(true)
	}
	for _, c := range o.Config.Clients {
		h.clients[c.Name] = h.newGroup(false)
	}
	for _, a := range o.Config.Aliases {
		h.aliases[a.Name] = h.newGroup(false)
	}
	for _, s := range observe.Signals {
		h.telemetry[s] = &TelemetryView{}
	}
	h.lastSlot = h.epoch.Truncate(h.res).Add(-h.res)
	h.since = h.epoch
	h.persist.savedFine, h.persist.savedCoarse = h.epoch.Truncate(h.res), h.epoch.Truncate(coarseStep)
	return h
}

func (h *Hub) newGroup(fine bool) *group {
	g := &group{t: newTotals(), fine: fine}
	if fine {
		w := h.cfg.UI.History.Window.D()
		g.ring = newRing(h.res, int((w+h.res-1)/h.res)+1)
	} else {
		g.ring = newRing(coarseStep, coarseSlots)
	}
	return g
}

// poke wakes the broadcaster, which sends the change within ui.stream.interval.
func (h *Hub) poke() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// groupsOf are the groups a request counts in. Under h.mu.
func (h *Hub) groupsOf(v *RequestView, modelKey string) []*group {
	gs := []*group{h.global}
	if g := h.backends[v.Backend]; g != nil {
		gs = append(gs, g)
	}
	if g := h.clients[v.Client]; g != nil {
		gs = append(gs, g)
	}
	if modelKey != "" {
		g := h.models[modelKey]
		if g == nil {
			g = h.newGroup(false)
			h.models[modelKey] = g
		}
		gs = append(gs, g)
	}
	if g := h.aliases[v.Alias]; g != nil {
		gs = append(gs, g)
	}
	return gs
}

// CallStarted starts tracking a request.
func (h *Hub) CallStarted(s observe.CallStart) observe.Call {
	h.mu.Lock()
	h.nextID++
	r := &record{h: h, v: RequestView{
		ID: strconv.FormatUint(h.nextID, 10), Arrived: s.Arrived, API: s.API, Client: s.Client,
		ClientAddress: s.ClientAddress, UserAgent: s.UserAgent, TraceID: s.TraceID, Phase: "routing",
	}, changed: true}
	h.active[r] = struct{}{}
	h.mu.Unlock()
	h.poke()
	return r
}

// record is one request being tracked. Its view is guarded by the hub's mu; its chunks are atomic, as the stream's
// path counts them without a lock.
type record struct {
	h        *Hub
	v        RequestView
	modelKey string
	// changed marks a step since the last frame; seen is the chunks already counted in the totals.
	changed    bool
	seen       int64
	chunks     atomic.Int64
	firstChunk atomic.Int64
	progress   atomic.Bool
}

// step changes the record under the hub's lock and sends the change.
func (r *record) step(f func(v *RequestView)) {
	r.h.mu.Lock()
	f(&r.v)
	r.changed = true
	r.h.mu.Unlock()
	r.h.poke()
}

func (r *record) Routed(rt observe.CallRoute) {
	r.step(func(v *RequestView) {
		v.Model, v.Stream, v.Alias, v.Backend, v.BackendModel = rt.Model, rt.Stream, rt.Alias, rt.Backend, rt.BackendModel
		if rt.Backend != "" && rt.ModelLabel != "" {
			r.modelKey = rt.Backend + "/" + rt.ModelLabel
		}
	})
}

func (r *record) Attempt(n int) {
	r.step(func(v *RequestView) { v.Attempts, v.Phase, v.RetryUntil = n, "upstream", nil })
}

func (r *record) Retrying(reason string, wait time.Duration) {
	until := r.h.clk.Now().Add(wait)
	r.step(func(v *RequestView) {
		v.Retries = append(v.Retries, Retry{Reason: reason, Wait: wait.Seconds()})
		v.Phase, v.RetryUntil = "retry_wait", &until
	})
}

func (r *record) Responding(status int) {
	r.step(func(v *RequestView) {
		v.Status, v.Phase = status, "receiving"
		if v.Stream {
			v.Phase = "streaming"
		}
	})
}

func (r *record) Usage(u observe.Usage) {
	r.step(func(v *RequestView) { t := tokens(u); v.Usage = &t })
}

func (r *record) Chunk() {
	if r.chunks.Add(1) == 1 {
		r.firstChunk.Store(r.h.clk.Now().UnixNano())
	}
	if !r.progress.Swap(true) {
		r.h.poke()
	}
}

func tokens(u observe.Usage) Tokens {
	return Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Reasoning: u.Reasoning}
}

func (r *record) Rejected(reason string, status int) {
	h := r.h
	h.mu.Lock()
	now := h.clk.Now()
	r.v.Phase, r.v.Outcome, r.v.Status = "rejected", reason, status
	for _, g := range h.groupsOf(&r.v, "") {
		g.t.Rejected[reason]++
		g.t.LastSeen = &now
		g.dirty = true
		g.ring.at(now).Rejected++
	}
	h.end(r, now)
	h.mu.Unlock()
	h.poke()
}

func (r *record) Finished(e observe.CallEnd) {
	h := r.h
	h.mu.Lock()
	now := h.clk.Now()
	h.countChunks(r, now)
	v := &r.v
	v.Phase, v.Outcome, v.ErrorType, v.Status, v.Attempts = "done", e.Outcome, e.ErrorType, e.Status, e.Attempts
	v.Duration, v.TTFC, v.CostMissing = e.Duration.Seconds(), e.TimeToFirstChunk.Seconds(), e.CostMissing
	v.FinishReasons, v.ResponseModel, v.RetryUntil = e.FinishReasons, e.ResponseModel, nil
	if e.Usage != nil {
		t := tokens(*e.Usage)
		v.Usage = &t
	}
	if e.Cost != nil {
		v.Cost = &Cost{Amount: e.Cost.Amount, Currency: e.Cost.Currency, Source: e.Cost.Source}
	}
	key := ""
	if e.Labels.Backend != "" {
		key = e.Labels.Backend + "/" + e.Labels.Model
	}
	for _, g := range h.groupsOf(v, key) {
		t := &g.t
		g.dirty = true
		t.Requests++
		t.Outcomes[e.Outcome]++
		t.DurationSum += e.Duration.Seconds()
		if e.TimeToFirstChunk > 0 {
			t.TTFCSum += e.TimeToFirstChunk.Seconds()
			t.TTFCCount++
		}
		t.LastSeen = &now
		s := g.ring.at(now)
		s.Requests++
		if e.Outcome != "ok" {
			s.Errors++
		}
		if u := v.Usage; u != nil && e.Usage != nil {
			addTokens(&t.Tokens, *u)
			s.Input += u.Input
			s.Output += u.Output
		}
		if c := v.Cost; c != nil {
			t.Cost[c.Currency] += c.Amount
			if s.Cost == nil {
				s.Cost = map[string]float64{}
			}
			s.Cost[c.Currency] += c.Amount
		}
	}
	h.end(r, now)
	h.mu.Unlock()
	h.poke()
}

func addTokens(t *Tokens, u Tokens) {
	t.Input += u.Input
	t.Output += u.Output
	t.CacheRead += u.CacheRead
	t.CacheWrite += u.CacheWrite
	t.Reasoning += u.Reasoning
}

// countChunks adds the chunks a record streamed since it was last counted to its groups. Under h.mu.
func (h *Hub) countChunks(r *record, now time.Time) {
	n := r.chunks.Load()
	d := n - r.seen
	if d <= 0 {
		return
	}
	r.seen = n
	for _, g := range h.groupsOf(&r.v, r.modelKey) {
		g.t.Chunks += d
		g.dirty = true
		g.ring.at(now).Chunks += d
	}
}

// end moves a record from the active ones to the recent ones. Under h.mu.
func (h *Hub) end(r *record, now time.Time) {
	delete(h.active, r)
	r.v.Ended = &now
	h.fill(r)
	h.ended = append(h.ended, r)
	h.addRecent(r.v)
	h.keep(r.v)
	h.obs.UIRecentRequests(len(h.recent))
}

// fill copies a record's chunks into its view. Under h.mu.
func (h *Hub) fill(r *record) {
	r.v.Chunks = r.chunks.Load()
	if ns := r.firstChunk.Load(); ns != 0 && r.v.FirstChunk == nil {
		t := time.Unix(0, ns).UTC()
		r.v.FirstChunk = &t
	}
}

// recentNewest are the recent requests, newest first. Under h.mu.
func (h *Hub) recentNewest() []RequestView {
	out := make([]RequestView, 0, len(h.recent))
	for i := range len(h.recent) {
		j := (h.recentAt - 1 - i + len(h.recent)) % len(h.recent)
		out = append(out, h.recent[j])
	}
	return out
}

// Totals are the gateway's totals since aigw started.
func (h *Hub) Totals() Totals {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.global.t
	t.Outcomes, t.Rejected, t.Cost = maps.Clone(t.Outcomes), maps.Clone(t.Rejected), maps.Clone(t.Cost)
	return t
}

// The tee's events the live view keeps.

func (h *Hub) AuthAttempt(realm, _, result string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.auth[realm]
	if m == nil {
		m = map[string]int64{}
		h.auth[realm] = m
	}
	m[result]++
}

func (h *Hub) AuthCacheEntries(n int) { h.mu.Lock(); h.authCache = n; h.mu.Unlock() }

func (h *Hub) PasswordChecksWaiting(delta int) { h.mu.Lock(); h.pwWaiting += delta; h.mu.Unlock() }

func (h *Hub) TelemetryExport(signal, outcome string, _ int, _ time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.telemetry[signal]; t != nil {
		if outcome == "ok" {
			t.OK++
		} else {
			t.Errors++
		}
	}
}

func (h *Hub) TelemetryDropped(signal string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.telemetry[signal]; t != nil {
		t.Dropped += int64(n)
	}
}

func (h *Hub) TelemetryQueue(signal string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.telemetry[signal]; t != nil {
		t.Queue = n
	}
}

func (h *Hub) HTTPActive(route string, delta int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.httpActive[route] += delta
}

func (h *Hub) UpstreamAttempt(b, outcome string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g := h.backends[b]; g != nil {
		if g.t.Attempts == nil {
			g.t.Attempts = map[string]int64{}
		}
		g.t.Attempts[outcome]++
		g.dirty = true
	}
}

func (h *Hub) UpstreamRetry(b, reason string, _ time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g := h.backends[b]; g != nil {
		if g.t.Retries == nil {
			g.t.Retries = map[string]int64{}
		}
		g.t.Retries[reason]++
		g.dirty = true
	}
}

func (h *Hub) DiscoveryPoll(b, outcome string, d time.Duration) {
	h.mu.Lock()
	h.polls[b] = &PollView{At: h.clk.Now(), Outcome: outcome, Duration: d.Seconds()}
	h.dirtyBE[b] = true
	h.mu.Unlock()
	h.poke()
}

func (h *Hub) BackendState(b string, _, _ bool, _ int, _ time.Time) {
	h.mu.Lock()
	h.dirtyBE[b] = true
	h.mu.Unlock()
	h.poke()
}

func (h *Hub) AliasTarget(alias, _ string, available bool) {
	h.mu.Lock()
	changed := h.aliasOn[alias] != available
	h.aliasOn[alias] = available
	if changed {
		h.dirtyAlias[alias] = true
	}
	h.mu.Unlock()
	if changed {
		h.poke()
	}
}

func (h *Hub) Ready(ready bool) {
	h.mu.Lock()
	changed := h.ready != ready
	h.ready = ready
	h.dirtySrv = h.dirtySrv || changed
	h.mu.Unlock()
	if changed {
		h.poke()
	}
}

func (h *Hub) ShuttingDown(on bool) {
	h.mu.Lock()
	changed := h.stopping != on
	h.stopping = on
	h.dirtySrv = h.dirtySrv || changed
	h.mu.Unlock()
	if changed {
		h.poke()
	}
}

// Sub is one stream's subscription: the frames built after its snapshot.
type Sub struct {
	c    chan Frame
	gone chan struct{}
}

// Frames are the frames for the stream, in order.
func (s *Sub) Frames() <-chan Frame { return s.c }

// Gone is closed when the hub drops the stream for falling ui.stream.buffer frames behind.
func (s *Sub) Gone() <-chan struct{} { return s.gone }

// Frame is one or more events, encoded as server-sent events.
type Frame struct {
	Data []byte
	// Events are the events in Data, with their sizes, for counting.
	Events []EventSize
}

// EventSize is one event in a frame.
type EventSize struct {
	Name  string
	Bytes int
}

func (f *Frame) add(name string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // the views are plain data
	}
	var b bytes.Buffer
	_ = sse.Write(&b, sse.Event{Name: name, Data: data})
	f.Data = append(f.Data, b.Bytes()...)
	f.Events = append(f.Events, EventSize{Name: name, Bytes: b.Len()})
}

// Subscribe starts a stream: its snapshot, and the frames after it.
func (h *Hub) Subscribe() (Frame, *Sub) {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	f := h.snapshot(false)
	s := &Sub{c: make(chan Frame, h.cfg.UI.Stream.Buffer), gone: make(chan struct{})}
	h.subs[s] = struct{}{}
	return f, s
}

// snapshot is a frame of everything, as of h.seq: for a new stream, or with all set, for every stream after a reset,
// which also clears what's waiting to be sent. Under h.bmu.
func (h *Hub) snapshot(all bool) Frame {
	h.mu.Lock()
	now := h.clk.Now()
	snap := Snapshot{
		Seq: h.seq, Now: now, Epoch: h.epoch, Server: h.serverView(), Clients: h.clientViews(),
		Backends: h.backendViews(nil), Aliases: h.aliasViews(nil), Recent: h.recentNewest(),
		History: h.history(now.Truncate(h.res).Add(-h.cfg.UI.History.Window.D()), now), Internals: h.internals(),
		Active: []RequestView{},
	}
	for r := range h.active {
		h.countChunks(r, now)
		h.fill(r)
		snap.Active = append(snap.Active, r.v)
	}
	slices.SortFunc(snap.Active, byArrival)
	// The groups are those the other streams have, so the next stats event's changes apply to this one too. With no
	// other streams, or for every stream, they're worked out now.
	if all || len(h.subs) == 0 || !h.cacheOK {
		h.cache = h.groupsNow(now)
		h.cacheOK = true
	}
	if all {
		for r := range h.active {
			r.changed = false
			r.progress.Store(false)
		}
		h.ended, h.dirtyBE, h.dirtyAlias = nil, map[string]bool{}, map[string]bool{}
		h.dirtySrv, h.dirtyClients = false, false
	}
	h.mu.Unlock()
	snap.Groups = h.cache.groups(nil)
	var f Frame
	f.add("snapshot", snap)
	return f
}

// Unsubscribe ends a stream's subscription.
func (h *Hub) Unsubscribe(s *Sub) {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	delete(h.subs, s)
}

func byArrival(a, b RequestView) int { return a.Arrived.Compare(b.Arrived) }

// Run builds frames until ctx is done: changes within ui.stream.interval of each other go in one frame, and once a
// slot (ui.history.resolution) the stats.
func (h *Hub) Run(ctx context.Context) {
	interval := h.cfg.UI.Stream.Interval.D()
	tick := time.NewTimer(h.untilNextSlot())
	defer tick.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			h.Frame(true)
			last = time.Now()
			tick.Reset(h.untilNextSlot())
		case <-h.wake:
			if wait := interval - time.Since(last); wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
			h.Frame(false)
			last = time.Now()
		}
	}
}

func (h *Hub) untilNextSlot() time.Duration {
	now := h.clk.Now()
	return now.Truncate(h.res).Add(h.res).Sub(now)
}

// Frame builds the frame of what changed since the last one and sends it to every stream; with stats, also the slots
// that ended and the groups that changed. Run calls it; tests call it to step the view.
func (h *Hub) Frame(stats bool) {
	start := time.Now()
	h.bmu.Lock()
	defer h.bmu.Unlock()
	h.mu.Lock()
	resnap := h.resnap
	h.resnap = false
	h.mu.Unlock()
	if resnap && len(h.subs) > 0 {
		if stats {
			h.mu.Lock()
			cur := h.clk.Now().Truncate(h.res)
			h.sample(cur.Add(-h.res))
			h.lastSlot = cur.Add(-h.res)
			h.mu.Unlock()
		}
		h.seq++
		f := h.snapshot(true)
		h.send(f)
		h.obs.UIFrame(time.Since(start))
		return
	}
	h.mu.Lock()
	now := h.clk.Now()
	req := RequestsEvent{Now: now, Upsert: []RequestView{}, Progress: []Progress{}, Ended: []RequestView{}}
	for r := range h.active {
		h.countChunks(r, now)
		progressed := r.progress.Swap(false)
		switch {
		case r.changed:
			r.changed = false
			h.fill(r)
			req.Upsert = append(req.Upsert, r.v)
		case progressed:
			h.fill(r)
			req.Progress = append(req.Progress, Progress{ID: r.v.ID, Chunks: r.v.Chunks, FirstChunk: r.v.FirstChunk})
		}
	}
	for _, r := range h.ended {
		req.Ended = append(req.Ended, r.v)
	}
	h.ended = nil
	slices.SortFunc(req.Upsert, byArrival)
	var be []BackendView
	var al []AliasView
	var srv *ServerEvent
	var cl []ClientView
	if h.dirtyClients {
		cl, h.dirtyClients = h.clientViews(), false
	}
	if len(h.dirtyBE) > 0 {
		be = h.backendViews(h.dirtyBE)
		h.dirtyBE = map[string]bool{}
	}
	if len(h.dirtyAlias) > 0 {
		al = h.aliasViews(h.dirtyAlias)
		h.dirtyAlias = map[string]bool{}
	}
	if h.dirtySrv {
		srv = &ServerEvent{Now: now, Ready: h.ready, ShuttingDown: h.stopping, Store: h.storeView()}
		h.dirtySrv = false
	}
	var st *StatsEvent
	var groups groupCache
	if stats {
		cur := now.Truncate(h.res)
		h.sample(cur.Add(-h.res))
		if len(h.subs) > 0 {
			st = &StatsEvent{Now: now, Slots: h.history(h.lastSlot.Add(h.res), cur), Internals: h.internals()}
			groups = h.groupsNow(now)
		}
		h.lastSlot = cur.Add(-h.res)
	}
	h.mu.Unlock()

	if len(h.subs) == 0 {
		h.cacheOK = false
		return
	}
	var f Frame
	h.seq++
	if len(req.Upsert)+len(req.Progress)+len(req.Ended) > 0 {
		req.Seq = h.seq
		f.add("requests", req)
	}
	if be != nil {
		f.add("backends", BackendsEvent{Seq: h.seq, Now: now, Backends: be})
	}
	if al != nil {
		f.add("aliases", AliasesEvent{Seq: h.seq, Now: now, Aliases: al})
	}
	if srv != nil {
		srv.Seq = h.seq
		f.add("server", srv)
	}
	if cl != nil {
		f.add("clients", ClientsEvent{Seq: h.seq, Now: now, Clients: cl})
	}
	if st != nil {
		st.Seq = h.seq
		st.Groups = groups.groups(&h.cache)
		h.cache = groups
		f.add("stats", st)
	}
	if len(f.Events) == 0 {
		h.seq--
		return
	}
	h.send(f)
	h.obs.UIFrame(time.Since(start))
}

// send hands a frame to every stream; one whose queue is full is dropped. Under h.bmu.
func (h *Hub) send(f Frame) {
	for s := range h.subs {
		select {
		case s.c <- f:
		default:
			delete(h.subs, s)
			close(s.gone)
		}
	}
}

// sample records the levels at the end of the slot that starts at t: the requests and streams in flight. Under h.mu.
func (h *Hub) sample(t time.Time) {
	active, streams := map[*group]int{}, map[*group]int{}
	for r := range h.active {
		for _, g := range h.groupsOf(&r.v, r.modelKey) {
			if !g.fine {
				continue
			}
			active[g]++
			if r.v.Phase == "streaming" {
				streams[g]++
			}
		}
	}
	for _, g := range append([]*group{h.global}, mapValues(h.backends)...) {
		s := g.ring.at(t)
		s.Active, s.Streams = active[g], streams[g]
	}
}

func mapValues(m map[string]*group) []*group {
	out := make([]*group, 0, len(m))
	for _, g := range m {
		out = append(out, g)
	}
	return out
}

// history are the gateway's and each backend's slots that start in [from, to). Under h.mu.
func (h *Hub) history(from, to time.Time) History {
	out := History{Global: h.global.ring.between(from, to), Backends: map[string][]Slot{}}
	if out.Global == nil {
		out.Global = []Slot{}
	}
	for name, g := range h.backends {
		s := g.ring.between(from, to)
		if s == nil {
			s = []Slot{}
		}
		out.Backends[name] = s
	}
	return out
}

// groupCache is every group's view, encoded, by group: what the streams were last sent.
type groupCache struct {
	global                             json.RawMessage
	backends, clients, models, aliases map[string]json.RawMessage
}

// groups are the groups in c that differ from prev, or all of them without prev.
func (c groupCache) groups(prev *groupCache) Groups {
	out := Groups{Backends: changed(c.backends, nil), Clients: changed(c.clients, nil), Models: changed(c.models, nil), Aliases: changed(c.aliases, nil)}
	if prev == nil {
		out.Global = c.global
		return out
	}
	if !bytes.Equal(c.global, prev.global) {
		out.Global = c.global
	}
	out.Backends = changed(c.backends, prev.backends)
	out.Clients = changed(c.clients, prev.clients)
	out.Models = changed(c.models, prev.models)
	out.Aliases = changed(c.aliases, prev.aliases)
	return out
}

func changed(now, prev map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range now {
		if p, ok := prev[k]; !ok || !bytes.Equal(p, v) {
			out[k] = v
		}
	}
	return out
}

// groupsNow works out every group's view. Under h.mu.
func (h *Hub) groupsNow(now time.Time) groupCache {
	active, streams := map[*group]int{}, map[*group]int{}
	for r := range h.active {
		for _, g := range h.groupsOf(&r.v, r.modelKey) {
			active[g]++
			if r.v.Phase == "streaming" {
				streams[g]++
			}
		}
	}
	lat := h.latency(now)
	view := func(g *group, latency *Latency, spending []SpendingView) json.RawMessage {
		v := GroupView{Totals: g.t, Active: active[g], Streams: streams[g], Latency: latency, Spending: spending}
		v.Rates = RateWindows{S10: g.ring.rates(now, rateWindows[0]), M1: g.ring.rates(now, rateWindows[1]), M5: g.ring.rates(now, rateWindows[2])}
		b, err := json.Marshal(v)
		if err != nil {
			panic(err) // plain data
		}
		return b
	}
	c := groupCache{
		global: view(h.global, lat[""], nil), backends: map[string]json.RawMessage{}, clients: map[string]json.RawMessage{},
		models: map[string]json.RawMessage{}, aliases: map[string]json.RawMessage{},
	}
	for k, g := range h.backends {
		l := lat[k]
		if l == nil {
			l = &Latency{}
		}
		c.backends[k] = view(g, l, nil)
	}
	for k, g := range h.clients {
		c.clients[k] = view(g, nil, h.spendingOf(k))
	}
	for k, g := range h.models {
		c.models[k] = view(g, nil, nil)
	}
	for k, g := range h.aliases {
		c.aliases[k] = view(g, nil, nil)
	}
	return c
}

// SetSpending gives the view how much of each of a client's spending limits is used, read once a slot: it falls back
// to 0 when a day, week or month begins, with nothing to say so.
func (h *Hub) SetSpending(uses func(client string) []spend.Use) {
	h.mu.Lock()
	h.spending = uses
	h.mu.Unlock()
}

// spendingOf is how much of a client's spending limits is used, as the UI shows it. Under h.mu.
func (h *Hub) spendingOf(client string) []SpendingView {
	if h.spending == nil {
		return nil
	}
	var out []SpendingView
	for _, u := range h.spending(client) {
		v := SpendingView{Window: u.Window, Used: u.Used, Spent: u.Spent, Uncounted: u.Uncounted, Began: u.Began, Resets: u.Resets}
		if !u.CountedSince.IsZero() {
			v.CountedSince = &u.CountedSince
		}
		out = append(out, v)
	}
	return out
}

// latency is the duration and time to first chunk of the routed calls among the recent requests that ended in the
// last minute and five minutes, for the gateway ("") and each backend. Under h.mu.
func (h *Hub) latency(now time.Time) map[string]*Latency {
	type samples struct{ d1, d5, t1, t5 []float64 }
	by := map[string]*samples{"": {}}
	for _, v := range h.recent {
		if v.Phase != "done" || v.Ended == nil || now.Sub(*v.Ended) > rateWindows[2] {
			continue
		}
		recent := now.Sub(*v.Ended) <= rateWindows[1]
		for _, k := range []string{"", v.Backend} {
			s := by[k]
			if s == nil {
				s = &samples{}
				by[k] = s
			}
			s.d5 = append(s.d5, v.Duration)
			if v.TTFC > 0 {
				s.t5 = append(s.t5, v.TTFC)
			}
			if recent {
				s.d1 = append(s.d1, v.Duration)
				if v.TTFC > 0 {
					s.t1 = append(s.t1, v.TTFC)
				}
			}
		}
	}
	out := map[string]*Latency{}
	for k, s := range by {
		out[k] = &Latency{Duration1m: percentiles(s.d1), Duration5m: percentiles(s.d5), TTFC1m: percentiles(s.t1), TTFC5m: percentiles(s.t5)}
	}
	return out
}

func percentiles(v []float64) Percentiles {
	if len(v) == 0 {
		return Percentiles{}
	}
	slices.Sort(v)
	rank := func(q float64) float64 { return v[max(0, int(math.Ceil(q*float64(len(v))))-1)] }
	return Percentiles{N: len(v), P50: rank(0.50), P95: rank(0.95), P99: rank(0.99)}
}

// internals are aigw's own state. Under h.mu.
func (h *Hub) internals() Internals {
	in := Internals{
		Auth: map[string]map[string]int64{}, AuthCache: h.authCache, PWWaiting: h.pwWaiting,
		Telemetry: map[string]TelemetryView{}, HTTPActive: map[string]int{}, Runtime: h.runtime(),
	}
	for realm, m := range h.auth {
		c := map[string]int64{}
		for k, v := range m {
			c[k] = v
		}
		in.Auth[realm] = c
	}
	for s, t := range h.telemetry {
		in.Telemetry[s] = *t
	}
	for r, n := range h.httpActive {
		if n != 0 {
			in.HTTPActive[r] = n
		}
	}
	if st := h.storeStats; st != nil {
		c := *st
		c.Operations, c.Refused = map[string]map[string]int64{}, maps.Clone(st.Refused)
		for op, m := range st.Operations {
			c.Operations[op] = maps.Clone(m)
		}
		if st.LastPing != nil {
			t := *st.LastPing
			c.LastPing = &t
		}
		if st.Size != nil {
			n := *st.Size
			c.Size = &n
		}
		if h.o.Store != nil {
			lv := LiveSaveView{Pending: len(h.pending), FailedSaves: h.persist.failed, Dropped: h.persist.dropped}
			if !h.persist.lastSave.IsZero() {
				t := h.persist.lastSave
				lv.LastSave = &t
			}
			c.Live = &lv
		}
		in.Store = &c
	}
	return in
}

// restoredView is what startup restored, a copy, or nil. Under h.mu.
func (h *Hub) restoredView() *RestoredView {
	if h.restored == nil {
		return nil
	}
	v := *h.restored
	return &v
}

// storeView is the store's state, a copy, or nil without a store. Under h.mu.
func (h *Hub) storeView() *StoreView {
	if h.store == nil {
		return nil
	}
	v := *h.store
	return &v
}

// The store's reports, for the Status page and the banner while it's down.

func (h *Hub) StoreOpened(driver string, schemaVersion int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.store = &StoreView{Driver: driver, SchemaVersion: schemaVersion, Up: true, Since: h.clk.Now()}
	h.storeStats = &StoreStats{Operations: map[string]map[string]int64{}, Refused: map[string]int64{}}
}

func (h *Hub) StoreOperation(op, outcome string, _ time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.storeStats == nil {
		return
	}
	m := h.storeStats.Operations[op]
	if m == nil {
		m = map[string]int64{}
		h.storeStats.Operations[op] = m
	}
	m[outcome]++
}

func (h *Hub) StoreState(st observe.StoreState) {
	h.mu.Lock()
	if h.store == nil {
		h.mu.Unlock()
		return
	}
	h.store.Up, h.store.Since, h.store.Error = st.Up, st.Since, st.Err
	h.dirtySrv = true
	h.mu.Unlock()
	h.poke()
}

func (h *Hub) StorePinged(at time.Time, size int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.storeStats == nil {
		return
	}
	h.storeStats.LastPing = &at
	if size >= 0 {
		h.storeStats.Size = &size
	}
}

func (h *Hub) StoreRefused(surface string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.storeStats != nil {
		h.storeStats.Refused[surface]++
	}
}

func (h *Hub) serverView() ServerView {
	rel := h.o.Relaxations
	if rel == nil {
		rel = []Relaxation{}
	}
	return ServerView{
		Version: h.o.Version, GoVersion: h.o.GoVersion, Started: h.epoch, Ready: h.ready, ShuttingDown: h.stopping,
		Readiness: h.cfg.Server.Readiness, Relaxations: rel, Costs: h.cfg.Costs.Enabled, TraceLink: h.cfg.UI.Links.Trace,
		RecentLimit: h.cfg.UI.RecentRequests,
		Resolution:  h.res.Seconds(), Window: h.cfg.UI.History.Window.D().Seconds(), Store: h.storeView(),
		Since: h.since, Kept: h.o.Store != nil, Restored: h.restoredView(),
	}
}

// clientViews are the clients as the UI shows them: the config file's, until SetClients gives every client. Under h.mu.
func (h *Hub) clientViews() []ClientView {
	if h.clientList != nil {
		return slices.Clone(h.clientList)
	}
	out := []ClientView{}
	for _, c := range h.cfg.Clients {
		out = append(out, FileClientView(c))
	}
	return out
}

// ModelsOf is a client's model restriction as the live view shows it: nil for none.
func ModelsOf(f *config.ModelFilter) *ModelsView {
	if f == nil {
		return nil
	}
	return &ModelsView{Include: f.Include, Exclude: f.Exclude}
}

// FileClientView is a config file's client as the UI shows it.
func FileClientView(c config.Client) ClientView {
	capture := c.CaptureContent
	if capture == "" {
		capture = "inherit"
	}
	return ClientView{Name: c.Name, Backends: c.Backends, Models: ModelsOf(c.Models), Limits: c.Limits, CaptureContent: capture, Source: config.SourceFile, Enabled: true}
}

// SetClients follows the clients as admins change them: every page gets the new list, and the totals of a client
// that's gone are dropped.
func (h *Hub) SetClients(views []ClientView) {
	h.mu.Lock()
	known := map[string]bool{}
	for _, v := range views {
		known[v.Name] = true
		if h.clients[v.Name] == nil {
			h.clients[v.Name] = h.newGroup(false)
		}
	}
	for name := range h.clients {
		if !known[name] {
			delete(h.clients, name)
		}
	}
	h.clientList = slices.Clone(views)
	h.dirtyClients = true
	h.mu.Unlock()
	h.poke()
}

// backendViews are the backends in only, or every backend, in the config's order. Under h.mu.
func (h *Hub) backendViews(only map[string]bool) []BackendView {
	out := []BackendView{}
	for _, b := range h.cfg.Backends {
		if only != nil && !only[b.Name] {
			continue
		}
		v := BackendView{Name: b.Name, Models: []string{}}
		if st, ok := h.o.Registry.Get(b.Name); ok {
			v.Ready, v.Up, v.Static, v.ForwardUnknown = st.Ready, st.Up, st.Static, st.ForwardUnknown
			v.Include, v.Exclude = st.Include, st.Exclude
			for _, m := range st.List {
				v.Models = append(v.Models, m.ID)
			}
			if !st.LastSuccess.IsZero() {
				t := st.LastSuccess
				v.LastSuccess = &t
			}
		}
		if p := h.polls[b.Name]; p != nil {
			pc := *p
			v.LastPoll = &pc
		}
		out = append(out, v)
	}
	return out
}

// aliasViews are the aliases in only, or every alias, in the config's order. Under h.mu.
func (h *Hub) aliasViews(only map[string]bool) []AliasView {
	out := []AliasView{}
	for _, a := range h.cfg.Aliases {
		if only != nil && !only[a.Name] {
			continue
		}
		b, m, _ := a.Split()
		out = append(out, AliasView{Name: a.Name, Backend: b, Model: m, Available: h.aliasOn[a.Name]})
	}
	return out
}

// readRuntime reads Go's runtime figures without stopping the world.
func readRuntime() RuntimeView {
	samples := []rtmetrics.Sample{
		{Name: "/sched/goroutines:goroutines"}, {Name: "/memory/classes/heap/objects:bytes"}, {Name: "/gc/cycles/total:gc-cycles"},
	}
	rtmetrics.Read(samples)
	v := RuntimeView{}
	if samples[0].Value.Kind() == rtmetrics.KindUint64 {
		v.Goroutines = int(samples[0].Value.Uint64()) //nolint:gosec // a count of goroutines fits an int
	}
	if samples[1].Value.Kind() == rtmetrics.KindUint64 {
		v.HeapBytes = samples[1].Value.Uint64()
	}
	if samples[2].Value.Kind() == rtmetrics.KindUint64 {
		v.GCCycles = samples[2].Value.Uint64()
	}
	return v
}
