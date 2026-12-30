package storetest

import (
	"context"
	"testing"

	"github.com/Scrin/aigw/internal/store"
)

func runSpending(t *testing.T, h Harness) {
	ctx := context.Background()
	d, cfg := h.New(t)
	s, _ := mustOpen(t, d, cfg)
	sp := s.Spending()
	if got, err := sp.Load(ctx, ""); err != nil || len(got) != 0 {
		t.Fatalf("an empty store: %+v %v", got, err)
	}
	day := func(instance, client, day, currency string, amount float64, uncounted int64) store.SpendingDay {
		return store.SpendingDay{Instance: instance, Client: client, Day: day, Currency: currency, Amount: amount, Uncounted: uncounted}
	}
	if err := sp.Save(ctx, []store.SpendingDay{
		day("a", "ci", "2026-12-08", "EUR", 0.1, 0), day("a", "ci", "2026-12-09", "EUR", 0.5, 2),
		day("a", "ci", "2026-12-09", "USD", 0.25, 0), day("a", "batch", "2026-12-09", "EUR", 1e-9, 0),
		day("b", "ci", "2026-12-09", "EUR", 7, 0), day("a", "ci", "2026-10-01", "EUR", 3, 0),
	}, "2026-11-01"); err != nil {
		t.Fatal(err)
	}
	// A save replaces a day's totals, so repeating one changes nothing; the others stay.
	upd := []store.SpendingDay{day("a", "ci", "2026-12-09", "EUR", 0.7, 3)}
	for range 2 {
		if err := sp.Save(ctx, upd, "2026-11-01"); err != nil {
			t.Fatal(err)
		}
	}
	// Kept across a reopen, by instance, client, day and currency; days before the limit are gone.
	_ = s.Close()
	s, _ = mustOpen(t, d, cfg)
	defer s.Close()
	sp = s.Spending()
	want := []store.SpendingDay{
		day("a", "batch", "2026-12-09", "EUR", 1e-9, 0), day("a", "ci", "2026-12-08", "EUR", 0.1, 0),
		day("a", "ci", "2026-12-09", "EUR", 0.7, 3), day("a", "ci", "2026-12-09", "USD", 0.25, 0), day("b", "ci", "2026-12-09", "EUR", 7, 0),
	}
	expect := func(what, from string, want []store.SpendingDay) {
		t.Helper()
		got, err := sp.Load(ctx, from)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s: %+v %v, want %+v", what, got, err, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: [%d] %+v, want %+v", what, i, got[i], want[i])
			}
		}
	}
	expect("everything", "", want)
	expect("from a day on", "2026-12-09", append(want[:1:1], want[2:]...))
	// Pruning takes every instance's days, with nothing to write too.
	if err := sp.Save(ctx, nil, "2026-12-09"); err != nil {
		t.Fatal(err)
	}
	expect("after pruning", "", append(want[:1:1], want[2:]...))
	if err := sp.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	expect("after Clear", "", nil)
}
