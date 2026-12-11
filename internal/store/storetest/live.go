package storetest

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/store"
)

// t0 is on a whole millisecond: stores keep times to the millisecond.
var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func rec(id uint64, ended time.Duration) store.LiveRecord {
	return store.LiveRecord{ID: id, Ended: t0.Add(ended), Doc: []byte{byte(id % 256)}}
}

func ids(rs []store.LiveRecord) []uint64 {
	var out []uint64
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func equalIDs(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func runLive(t *testing.T, h Harness) {
	ctx := context.Background()
	d, cfg := h.New(t)
	s, _ := mustOpen(t, d, cfg)
	l := s.Live()
	all := store.LiveQuery{Requests: 100}
	st, err := l.Load(ctx, "a", all)
	if err != nil || st.Found || len(st.Requests) != 0 {
		t.Fatalf("an empty store: %+v %v", st, err)
	}
	meta := store.LiveMeta{Since: t0, NextID: 9, Resolution: time.Second, SavedAt: t0.Add(time.Minute)}
	batch := store.LiveBatch{
		Meta: meta, Requests: []store.LiveRecord{rec(3, 3*time.Second), rec(1, time.Second), rec(2, 2*time.Second)},
		Groups: []store.LiveGroup{{Kind: "global", Name: "", Doc: []byte("g")}, {Kind: "client", Name: "agent", Doc: []byte("c")}},
		Slots: []store.LiveSlot{
			{Kind: "global", At: t0, Doc: []byte("s0")},
			{Kind: "global", At: t0.Add(time.Second), Doc: []byte("s1")},
			{Kind: "client", Name: "agent", At: t0, Doc: []byte("c0")},
		},
		AllGroups: true,
	}
	if err := l.Save(ctx, "a", batch); err != nil {
		t.Fatal(err)
	}
	if err := l.Save(ctx, "b", store.LiveBatch{Meta: meta, Requests: []store.LiveRecord{rec(1, time.Second)}}); err != nil {
		t.Fatal(err)
	}
	st, err = l.Load(ctx, "a", all)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Found || st.Meta.NextID != 9 || !st.Meta.Since.Equal(t0) || st.Meta.Resolution != time.Second || !st.Meta.SavedAt.Equal(meta.SavedAt) {
		t.Errorf("meta %+v", st.Meta)
	}
	if got := ids(st.Requests); !equalIDs(got, []uint64{1, 2, 3}) {
		t.Errorf("requests %v, want oldest first", got)
	}
	if len(st.Requests) == 3 && (!st.Requests[0].Ended.Equal(t0.Add(time.Second)) || !bytes.Equal(st.Requests[2].Doc, []byte{3})) {
		t.Errorf("a request came back as %+v", st.Requests[0])
	}
	if len(st.Groups) != 2 || len(st.Slots) != 3 {
		t.Errorf("groups %+v, slots %+v", st.Groups, st.Slots)
	}
	if len(st.Others) != 1 || st.Others[0] != "b" {
		t.Errorf("others %v", st.Others)
	}
	// Bounds: the newest two, ended after the first second; slots from the second on.
	st, _ = l.Load(ctx, "a", store.LiveQuery{Requests: 2, EndedAfter: t0.Add(time.Second), SlotsAfter: t0.Add(time.Second)})
	if got := ids(st.Requests); !equalIDs(got, []uint64{2, 3}) || len(st.Slots) != 1 || !bytes.Equal(st.Slots[0].Doc, []byte("s1")) {
		t.Errorf("bounded: requests %v, slots %+v", got, st.Slots)
	}
	// An upsert replaces; pruning keeps the newest, cuts slots by kind, and ages out every instance's requests.
	upd := rec(3, 3*time.Second)
	upd.Doc = []byte("new")
	if err := l.Save(ctx, "a", store.LiveBatch{
		Meta: meta, Requests: []store.LiveRecord{upd, rec(4, 4*time.Second)}, Groups: []store.LiveGroup{{Kind: "global", Doc: []byte("g2")}},
		AllGroups: true, KeepRequests: 3, SlotsBefore: map[string]time.Time{"global": t0.Add(time.Second)},
		EndedBefore: t0.Add(1500 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	st, _ = l.Load(ctx, "a", all)
	if got := ids(st.Requests); !equalIDs(got, []uint64{2, 3, 4}) {
		t.Errorf("after pruning: %v", got)
	}
	for _, r := range st.Requests {
		if r.ID == 3 && !bytes.Equal(r.Doc, []byte("new")) {
			t.Errorf("an upsert didn't replace: %q", r.Doc)
		}
	}
	if len(st.Groups) != 1 || !bytes.Equal(st.Groups[0].Doc, []byte("g2")) {
		t.Errorf("AllGroups didn't replace the groups: %+v", st.Groups)
	}
	if len(st.Slots) != 2 { // the global slot at 1s, and the client's (another kind, not cut)
		t.Errorf("slots after cutting the global ones before 1s: %+v", st.Slots)
	}
	if st, _ := l.Load(ctx, "b", all); len(st.Requests) != 0 {
		t.Errorf("another instance's old request outlived EndedBefore: %v", ids(st.Requests))
	}
	// Kept across a reopen; a reset forgets one instance only.
	_ = s.Close()
	s, _ = mustOpen(t, d, cfg)
	defer s.Close()
	l = s.Live()
	if st, _ := l.Load(ctx, "a", all); !st.Found || len(st.Requests) != 3 {
		t.Errorf("after a reopen: %+v", st)
	}
	if err := l.Reset(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if st, _ := l.Load(ctx, "a", all); st.Found || len(st.Requests)+len(st.Groups)+len(st.Slots) != 0 {
		t.Errorf("after a reset: %+v", st)
	}
	if st, _ := l.Load(ctx, "b", all); !st.Found {
		t.Error("a reset of one instance forgot another")
	}
}

func runSessions(t *testing.T, h Harness) {
	ctx := context.Background()
	d, cfg := h.New(t)
	s, _ := mustOpen(t, d, cfg)
	ss := s.Sessions()
	if err := ss.Put(ctx, "a", []store.Session{{Key: "k2", Doc: []byte("2")}, {Key: "k1", Doc: []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	if err := ss.Put(ctx, "a", []store.Session{{Key: "k3", Doc: []byte("3")}, {Key: "k1", Doc: []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	if err := ss.Put(ctx, "b", []store.Session{{Key: "k9", Doc: []byte("9")}}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, _ = mustOpen(t, d, cfg)
	defer s.Close()
	ss = s.Sessions()
	got, err := ss.Take(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "k1" || got[1].Key != "k3" || !bytes.Equal(got[1].Doc, []byte("3")) {
		t.Errorf("taken %+v: want the last Put's, by key", got)
	}
	if again, _ := ss.Take(ctx, "a"); len(again) != 0 {
		t.Errorf("taken twice: %+v", again)
	}
	if err := ss.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := ss.Take(ctx, "b"); len(b) != 0 {
		t.Errorf("after Clear: %+v", b)
	}
}
