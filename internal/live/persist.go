package live

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/store"
)

// Keeping the live view across restarts (store.live): finished requests, every group's totals and the history slots
// are saved behind, every store.live.flush_interval, and restored at startup. The gateway never waits for a save.

// docVersion is the saved documents' format. A new format always comes with a schema migration, so an older aigw never
// meets a newer one: what aigw can't read is damaged, not newer.
const docVersion = 1

// The saved documents: a request as the wire has it, a group's totals, a slot, each in a versioned envelope.
type (
	savedRequest struct {
		V int         `json:"v"`
		R RequestView `json:"r"`
	}
	savedGroup struct {
		V int    `json:"v"`
		T Totals `json:"t"`
	}
	savedSlot struct {
		V int  `json:"v"`
		S Slot `json:"s"`
	}
)

// The kinds of group, as the store keeps them.
const (
	kindGlobal  = "global"
	kindBackend = "backend"
	kindClient  = "client"
	kindModel   = "model"
	kindAlias   = "alias"
)

// persistState is what the saver keeps between saves. Under h.mu.
type persistState struct {
	// savedFine and savedCoarse are the first slot of each kind not yet saved.
	savedFine, savedCoarse time.Time
	// allGroups makes the next save send every group, so the store drops the ones no longer configured; scrub makes it
	// rewrite every request kept, without client details.
	allGroups, scrub bool
	lastSave         time.Time
	failed, dropped  int64
	failing          bool
}

func (h *Hub) instance() string { return h.cfg.Store.Live.Instance }

// keep records a finished request for the next save. Under h.mu. Past ui.recent_requests waiting, the oldest is
// dropped: it would have left the ring by then anyway.
func (h *Hub) keep(v RequestView) {
	if h.o.Store == nil {
		return
	}
	h.pending = append(h.pending, h.saveable(v))
	if over := len(h.pending) - h.cfg.UI.RecentRequests; over > 0 {
		h.pending = h.pending[over:]
		h.persist.dropped += int64(over)
		h.obs.UIPersistDropped(over)
	}
}

// saveable is a request as it's saved: without client address and user agent unless store.live.client_details.
func (h *Hub) saveable(v RequestView) RequestView {
	if !h.cfg.Store.Live.ClientDetails {
		v.ClientAddress, v.UserAgent = "", ""
	}
	return v
}

// SetStore keeps the live view in l (store.live). It's given once, before any request: the store opens after the
// hub, which is told about it.
func (h *Hub) SetStore(l store.Live) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.o.Store = l
}

// Restore reads the kept view and fills the ring, the totals and the slots from it, before the server listens. A
// record it can't read is skipped and counted. If the whole load fails, the hub stays empty and the error says why;
// the first save then replaces what couldn't be read.
func (h *Hub) Restore(ctx context.Context) error {
	if h.o.Store == nil {
		return nil
	}
	now := h.clk.Now()
	window := h.cfg.UI.History.Window.D()
	coarse := time.Duration(coarseSlots) * coarseStep
	st, err := h.o.Store.Load(ctx, h.instance(), store.LiveQuery{
		Requests: h.cfg.UI.RecentRequests, EndedAfter: now.Add(-h.cfg.Store.Live.MaxAge.D()),
		SlotsAfter: now.Add(-max(window, coarse)),
	})
	// Nothing logs while holding h.mu: a log line can go to OTLP, whose pipeline reports back to the hub.
	if err == nil && len(st.Others) > 0 {
		h.log.Info("the store keeps a live view for other instances too", "instances", st.Others, "instance", h.instance())
	}
	h.mu.Lock()
	h.persist.allGroups = true
	if err != nil || !st.Found {
		h.mu.Unlock()
		return err
	}
	h.since = st.Meta.Since
	counts := map[[2]string]int{}
	count := func(kind string, ok bool) {
		r := "dropped"
		if ok {
			r = "restored"
		}
		counts[[2]string{kind, r}]++
	}
	var maxID uint64
	n := 0
	for _, rec := range st.Requests {
		var d savedRequest
		if err := json.Unmarshal(rec.Doc, &d); err != nil || d.V != docVersion || d.R.Ended == nil {
			count("requests", false)
			continue
		}
		v := d.R
		if !h.cfg.Store.Live.ClientDetails && (v.ClientAddress != "" || v.UserAgent != "") {
			v.ClientAddress, v.UserAgent = "", ""
			h.persist.scrub = true
		}
		h.addRecent(v)
		maxID = max(maxID, rec.ID)
		n++
		count("requests", true)
	}
	h.nextID = max(h.nextID, maxID)
	if st.Meta.NextID > 0 {
		h.nextID = max(h.nextID, st.Meta.NextID-1)
	}
	for _, g := range st.Groups {
		var d savedGroup
		grp := h.groupOf(g.Kind, g.Name, true)
		if grp == nil || json.Unmarshal(g.Doc, &d) != nil || d.V != docVersion {
			count("groups", false)
			continue
		}
		grp.t = d.T
		if grp.t.Outcomes == nil {
			grp.t.Outcomes = map[string]int64{}
		}
		if grp.t.Rejected == nil {
			grp.t.Rejected = map[string]int64{}
		}
		if grp.t.Cost == nil {
			grp.t.Cost = map[string]float64{}
		}
		count("groups", true)
	}
	resolutionChanged := false
	for _, sl := range st.Slots {
		var d savedSlot
		grp := h.groupOf(sl.Kind, sl.Name, false)
		if grp == nil || json.Unmarshal(sl.Doc, &d) != nil || d.V != docVersion {
			count("slots", false)
			continue
		}
		if grp.fine && st.Meta.Resolution != h.res {
			resolutionChanged = true
			count("slots", false)
			continue
		}
		count("slots", grp.ring.put(d.S, now))
	}
	h.restored = &RestoredView{Requests: n, Until: st.Meta.SavedAt}
	h.obs.UIRecentRequests(len(h.recent))
	since := h.since
	h.mu.Unlock()
	for k, c := range counts {
		h.obs.UIRestored(k[0], k[1], c)
	}
	if resolutionChanged {
		h.log.Info("ui.history.resolution changed: the kept history at the old resolution is dropped",
			"was", st.Meta.Resolution, "now", h.res)
	}
	h.log.Log(ctx, logging.LevelNotice, "live view restored", "instance", h.instance(), "requests", n,
		"since", since, "saved", st.Meta.SavedAt, "dropped", counts[[2]string{"requests", "dropped"}]+counts[[2]string{"groups", "dropped"}]+counts[[2]string{"slots", "dropped"}])
	return nil
}

// addRecent puts a finished request in the ring. Under h.mu.
func (h *Hub) addRecent(v RequestView) {
	limit := h.cfg.UI.RecentRequests
	if len(h.recent) < limit {
		h.recent = append(h.recent, v)
	} else {
		h.recent[h.recentAt] = v
	}
	h.recentAt = (h.recentAt + 1) % limit
}

// groupOf finds a group by the kind and name the store keeps it under, or nil when the config no longer has it. A
// model of a configured backend is made, when create is set. Under h.mu.
func (h *Hub) groupOf(kind, name string, create bool) *group {
	switch kind {
	case kindGlobal:
		return h.global
	case kindBackend:
		return h.backends[name]
	case kindClient:
		return h.clients[name]
	case kindAlias:
		return h.aliases[name]
	case kindModel:
		if g := h.models[name]; g != nil {
			return g
		}
		backend, _, ok := strings.Cut(name, "/")
		if !ok || h.backends[backend] == nil || !create {
			return nil
		}
		g := h.newGroup(false)
		h.models[name] = g
		return g
	}
	return nil
}

// Persist saves what changed every store.live.flush_interval, until ctx is done.
func (h *Hub) Persist(ctx context.Context) {
	if h.o.Store == nil {
		return
	}
	for h.clk.Sleep(ctx, h.cfg.Store.Live.FlushInterval.D()) == nil {
		_ = h.Save(ctx) // a failure is counted, logged and retried by the next save
	}
}

// Save writes what changed since the last save in one batch: the requests that ended, the groups whose totals
// changed, and the slots that are complete; and prunes what's past the limits. The hub's lock is held only to copy;
// a failed save keeps everything for the next.
func (h *Hub) Save(ctx context.Context) error {
	if h.o.Store == nil {
		return nil
	}
	h.saveMu.Lock()
	defer h.saveMu.Unlock()

	h.mu.Lock()
	now := h.clk.Now()
	b := store.LiveBatch{
		Meta:         store.LiveMeta{Since: h.since, NextID: h.nextID + 1, Resolution: h.res, SavedAt: now},
		AllGroups:    h.persist.allGroups,
		KeepRequests: h.cfg.UI.RecentRequests,
		EndedBefore:  now.Add(-h.cfg.Store.Live.MaxAge.D()),
	}
	reqs := h.pending
	h.pending = nil
	scrub := h.persist.scrub
	if scrub {
		reqs = append(h.recentNewest(), reqs...)
	}
	type groupCopy struct {
		kind, name string
		t          Totals
		g          *group
	}
	var groups []groupCopy
	add := func(kind, name string, g *group) {
		if !g.dirty && !b.AllGroups {
			return
		}
		t := g.t
		t.Outcomes, t.Rejected, t.Cost = maps.Clone(t.Outcomes), maps.Clone(t.Rejected), maps.Clone(t.Cost)
		t.Attempts, t.Retries = maps.Clone(t.Attempts), maps.Clone(t.Retries)
		groups = append(groups, groupCopy{kind, name, t, g})
		g.dirty = false
	}
	add(kindGlobal, "", h.global)
	for _, set := range []struct {
		kind string
		m    map[string]*group
	}{{kindBackend, h.backends}, {kindClient, h.clients}, {kindModel, h.models}, {kindAlias, h.aliases}} {
		for name, g := range set.m {
			add(set.kind, name, g)
		}
	}
	// Fine slots up to the last one sampled (its levels are in), coarse ones up to the one in progress.
	fineTo, coarseTo := h.lastSlot.Add(h.res), now.Truncate(coarseStep)
	var slots []store.LiveSlot
	addFine := func(kind, name string, g *group) {
		for _, sl := range g.ring.kept(h.persist.savedFine, fineTo) {
			slots = append(slots, store.LiveSlot{Kind: kind, Name: name, At: sl.At, Doc: mustJSON(savedSlot{V: docVersion, S: sl})})
		}
	}
	addCoarse := func(kind, name string, g *group) {
		for _, sl := range g.ring.kept(h.persist.savedCoarse, coarseTo) {
			slots = append(slots, store.LiveSlot{Kind: kind, Name: name, At: sl.At, Doc: mustJSON(savedSlot{V: docVersion, S: sl})})
		}
	}
	addFine(kindGlobal, "", h.global)
	for name, g := range h.backends {
		addFine(kindBackend, name, g)
	}
	for _, set := range []struct {
		kind string
		m    map[string]*group
	}{{kindClient, h.clients}, {kindModel, h.models}, {kindAlias, h.aliases}} {
		for name, g := range set.m {
			addCoarse(set.kind, name, g)
		}
	}
	h.mu.Unlock()

	for _, v := range reqs {
		id := parseID(v.ID)
		b.Requests = append(b.Requests, store.LiveRecord{ID: id, Ended: *v.Ended, Doc: mustJSON(savedRequest{V: docVersion, R: h.saveable(v)})})
	}
	for _, g := range groups {
		b.Groups = append(b.Groups, store.LiveGroup{Kind: g.kind, Name: g.name, Doc: mustJSON(savedGroup{V: docVersion, T: g.t})})
	}
	b.Slots = slots
	window := h.cfg.UI.History.Window.D()
	coarse := time.Duration(coarseSlots) * coarseStep
	b.SlotsBefore = map[string]time.Time{
		kindGlobal: now.Add(-window), kindBackend: now.Add(-window),
		kindClient: now.Add(-coarse), kindModel: now.Add(-coarse), kindAlias: now.Add(-coarse),
	}
	err := h.o.Store.Save(ctx, h.instance(), b)

	h.mu.Lock()
	if err != nil {
		// Keep it all for the next save: the requests ahead of those that ended since, the groups dirty again.
		if !scrub {
			h.pending = append(reqs, h.pending...)
			if over := len(h.pending) - h.cfg.UI.RecentRequests; over > 0 {
				h.pending = h.pending[over:]
				h.persist.dropped += int64(over)
				h.obs.UIPersistDropped(over)
			}
		}
		for _, g := range groups {
			g.g.dirty = true
		}
		h.persist.failed++
		first, pending := !h.persist.failing, len(h.pending)
		h.persist.failing = true
		h.obs.UIPersistPending(pending)
		h.mu.Unlock()
		if first {
			h.log.Warn("saving the live view failed; retrying at each flush", "err", err, "pending", pending)
		}
		return err
	}
	recovered, failed := h.persist.failing, h.persist.failed
	h.persist.failing, h.persist.allGroups, h.persist.scrub = false, false, false
	h.persist.savedFine, h.persist.savedCoarse = fineTo, coarseTo
	h.persist.lastSave = now
	h.obs.UIPersistSaved(now)
	h.obs.UIPersistPending(len(h.pending))
	h.mu.Unlock()
	if recovered {
		h.log.Log(ctx, logging.LevelNotice, "saving the live view works again", "failed_saves", failed)
	}
	return nil
}

// Reset forgets the totals, the history and the finished requests, here and, with a kept view, in the store: an
// admin's "reset totals and history". Requests in flight carry on. Every page gets a fresh snapshot. If the store
// can't forget, nothing is reset.
func (h *Hub) Reset(ctx context.Context) error {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	if h.o.Store != nil {
		if err := h.o.Store.Reset(ctx, h.instance()); err != nil {
			return err
		}
	}
	h.mu.Lock()
	now := h.clk.Now()
	for _, g := range append([]*group{h.global}, append(append(append(mapValues(h.backends), mapValues(h.clients)...), mapValues(h.models)...), mapValues(h.aliases)...)...) {
		g.t = newTotals()
		g.ring = h.newGroup(g.fine).ring
		g.dirty = false
	}
	h.models = map[string]*group{}
	h.recent, h.recentAt, h.pending = nil, 0, nil
	h.since, h.restored = now, nil
	h.persist.allGroups, h.persist.scrub = true, false
	h.persist.savedFine, h.persist.savedCoarse = now.Truncate(h.res), now.Truncate(coarseStep)
	h.resnap = true
	h.obs.UIRecentRequests(0)
	h.obs.UIPersistPending(0)
	h.mu.Unlock()
	h.log.Log(ctx, logging.LevelNotice, "live view reset", "kept", h.o.Store != nil)
	h.poke()
	return nil
}

// FinalSave is the last save, at shutdown, once the server has stopped and every request has ended. A store that's
// down loses what's waiting, and the log says how much.
func (h *Hub) FinalSave(ctx context.Context) {
	if h.o.Store == nil {
		return
	}
	if err := h.Save(ctx); err != nil {
		h.mu.Lock()
		n := len(h.pending)
		h.mu.Unlock()
		h.log.Warn("the live view wasn't saved at shutdown", "err", err, "requests_lost", n)
	}
}

func parseID(s string) uint64 {
	var n uint64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + uint64(c-'0')
	}
	return n
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain data
	}
	return b
}
