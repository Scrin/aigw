package memory

import (
	"context"
	"maps"
	"slices"
	"sort"

	"github.com/Scrin/aigw/internal/store"
)

func (o *open) Live() store.Live         { return memLive{o.s} }
func (o *open) Sessions() store.Sessions { return memSessions{o.s} }

type memLive struct{ s *Store }

func (l memLive) Load(ctx context.Context, instance string, q store.LiveQuery) (store.LiveState, error) {
	var st store.LiveState
	if err := ctx.Err(); err != nil {
		return st, err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	for name := range l.s.live {
		if name != instance {
			st.Others = append(st.Others, name)
		}
	}
	slices.Sort(st.Others)
	v := l.s.live[instance]
	if v == nil {
		return st, nil
	}
	st.Found, st.Meta = true, v.meta
	var reqs []store.LiveRecord
	for _, r := range v.requests {
		if r.Ended.After(q.EndedAfter) {
			reqs = append(reqs, r)
		}
	}
	sort.Slice(reqs, func(i, j int) bool { return newer(reqs[j], reqs[i]) })
	if len(reqs) > q.Requests {
		reqs = reqs[len(reqs)-q.Requests:]
	}
	st.Requests = reqs
	for _, k := range slices.SortedFunc(maps.Keys(v.groups), func(a, b [2]string) int {
		if a[0] != b[0] {
			return compare(a[0], b[0])
		}
		return compare(a[1], b[1])
	}) {
		st.Groups = append(st.Groups, v.groups[k])
	}
	for _, sl := range v.slots {
		if !sl.At.Before(q.SlotsAfter) {
			st.Slots = append(st.Slots, sl)
		}
	}
	sort.Slice(st.Slots, func(i, j int) bool {
		a, b := st.Slots[i], st.Slots[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.At.Before(b.At)
	})
	return st, nil
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// newer reports whether a ended after b, the ID breaking ties.
func newer(a, b store.LiveRecord) bool {
	if !a.Ended.Equal(b.Ended) {
		return a.Ended.After(b.Ended)
	}
	return a.ID > b.ID
}

func (l memLive) Save(ctx context.Context, instance string, b store.LiveBatch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	v := l.s.live[instance]
	if v == nil {
		v = &liveView{requests: map[uint64]store.LiveRecord{}, groups: map[[2]string]store.LiveGroup{}, slots: map[liveSlotKey]store.LiveSlot{}}
		l.s.live[instance] = v
	}
	v.meta = b.Meta
	for _, r := range b.Requests {
		v.requests[r.ID] = r
	}
	if b.AllGroups {
		v.groups = map[[2]string]store.LiveGroup{}
	}
	for _, g := range b.Groups {
		v.groups[[2]string{g.Kind, g.Name}] = g
	}
	for _, sl := range b.Slots {
		v.slots[liveSlotKey{sl.Kind, sl.Name, sl.At}] = sl
	}
	if b.KeepRequests > 0 && len(v.requests) > b.KeepRequests {
		all := slices.Collect(maps.Values(v.requests))
		sort.Slice(all, func(i, j int) bool { return newer(all[i], all[j]) })
		for _, r := range all[b.KeepRequests:] {
			delete(v.requests, r.ID)
		}
	}
	for k := range v.slots {
		if before, ok := b.SlotsBefore[k.kind]; ok && k.at.Before(before) {
			delete(v.slots, k)
		}
	}
	if !b.EndedBefore.IsZero() {
		for _, other := range l.s.live {
			for id, r := range other.requests {
				if r.Ended.Before(b.EndedBefore) {
					delete(other.requests, id)
				}
			}
		}
	}
	return nil
}

func (l memLive) Reset(ctx context.Context, instance string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	delete(l.s.live, instance)
	return nil
}

type memSessions struct{ s *Store }

func (m memSessions) Put(ctx context.Context, instance string, ss []store.Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	m.s.sessions[instance] = slices.Clone(ss)
	return nil
}

func (m memSessions) Take(ctx context.Context, instance string) ([]store.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	out := m.s.sessions[instance]
	delete(m.s.sessions, instance)
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m memSessions) Clear(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	m.s.sessions = map[string][]store.Session{}
	return nil
}
