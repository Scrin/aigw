package spend

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
	"github.com/Scrin/aigw/internal/store/storetest"
)

// recorder keeps what the ledger reports.
type recorder struct {
	mu        sync.Mutex
	uncounted map[string]int
	unsaved   int
}

func (r *recorder) SpendingUncounted(client, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.uncounted == nil {
		r.uncounted = map[string]int{}
	}
	r.uncounted[client+" "+reason]++
}

func (r *recorder) SpendingUnsaved(n int) { r.mu.Lock(); r.unsaved = n; r.mu.Unlock() }

// bench is a ledger over a clock and limits a test sets.
type bench struct {
	*Ledger
	t      *testing.T
	clk    *clock.Manual
	obs    *recorder
	logs   *bytes.Buffer
	limits atomic.Pointer[map[string]*config.SpendingLimits]
}

func (b *bench) limit(limits map[string]*config.SpendingLimits) { b.limits.Store(&limits) }

func (b *bench) set() *config.ClientSet {
	cfg := config.Default()
	var list []config.Client
	for name, l := range *b.limits.Load() {
		c := config.Client{Name: name}
		if l != nil {
			c.Limits = &config.ClientLimits{Spending: l}
		}
		list = append(list, c)
	}
	return cfg.NewClientSet(list, nil, nil)
}

func newBench(t *testing.T, at, zone string, s store.Spending) *bench {
	t.Helper()
	b := &bench{t: t, clk: clock.NewManual(instant(t, at)), obs: &recorder{}, logs: &bytes.Buffer{}}
	b.limit(nil)
	cfg := config.Default()
	cfg.Limits.TimeZone = zone
	b.Ledger = New(Options{Config: cfg, Clients: b.set, Clock: b.clk, Observer: b.obs, Store: s, Log: slog.New(slog.NewTextHandler(b.logs, nil))})
	return b
}

// restart is a new ledger at the same time with the same limits, over the store.
func (b *bench) restart(s store.Spending) *bench {
	b.t.Helper()
	n := newBench(b.t, b.clk.Now().Format(time.RFC3339), b.o.Config.Limits.TimeZone, s)
	n.limits.Store(b.limits.Load())
	if err := n.Load(ctx); err != nil {
		b.t.Fatal(err)
	}
	return n
}

var ctx = context.Background()

func (b *bench) expect(what, client string, want map[string]float64) {
	b.t.Helper()
	got := map[string]float64{}
	for _, u := range b.Uses(client) {
		got[u.Window] = u.Used
	}
	if len(got) != len(want) {
		b.t.Errorf("%s: %v, want %v", what, got, want)
		return
	}
	for w, v := range want {
		if got[w] != v {
			b.t.Errorf("%s: %s %v, want %v", what, w, got[w], v)
		}
	}
}

func (b *bench) exhausted(client string) (string, string) {
	w, at := b.Exhausted(ctx, client, b.Ledger.limits(client))
	if w == "" {
		return "", ""
	}
	return w, at.Format(time.RFC3339)
}

func daily(a config.Amounts) *config.SpendingLimits { return &config.SpendingLimits{Daily: a} }

// TestSharedAcrossCurrencies: with 1 EUR or 1.20 USD a day, 0.50 EUR is half, and what's left can go in either.
func TestSharedAcrossCurrencies(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 1, "USD": 1.2}), "free": nil})
	b.expect("nothing spent", "ci", map[string]float64{"daily": 0})
	b.Charge(ctx, "ci", "EUR", 0.5)
	b.expect("half in euros", "ci", map[string]float64{"daily": 0.5})
	b.Charge(ctx, "ci", "USD", 0.3)
	b.expect("and a quarter in dollars", "ci", map[string]float64{"daily": 0.75})
	if w, _ := b.exhausted("ci"); w != "" {
		t.Errorf("used up at 75%%: %s", w)
	}
	b.Charge(ctx, "ci", "USD", 0.3)
	b.expect("all of it", "ci", map[string]float64{"daily": 1})
	if w, at := b.exhausted("ci"); w != "daily" || at != "2026-12-31T00:00:00Z" {
		t.Errorf("used up: %q until %s", w, at)
	}
	b.expect("a client without a limit", "free", nil)
	if w, _ := b.exhausted("free"); w != "" {
		t.Errorf("a client without a limit is refused: %s", w)
	}
	if u := b.Uses("ci")[0]; u.Spent["EUR"] != 0.5 || u.Spent["USD"] != 0.6 {
		t.Errorf("spent %v", u.Spent)
	}
}

// TestResets: each window begins again by itself, without a timer or a call.
func TestResets(t *testing.T) {
	b := newBench(t, "2026-12-30T23:00:00+01:00", "Europe/Paris", nil) // a Wednesday
	b.limit(map[string]*config.SpendingLimits{"ci": {Daily: config.Amounts{"EUR": 1}, Weekly: config.Amounts{"EUR": 4}, Monthly: config.Amounts{"EUR": 10}}})
	b.Charge(ctx, "ci", "EUR", 1)
	b.expect("Wednesday", "ci", map[string]float64{"daily": 1, "weekly": 0.25, "monthly": 0.1})
	b.clk.Set(instant(t, "2026-12-30T23:59:59+01:00"))
	if w, at := b.exhausted("ci"); w != "daily" || at != "2026-12-31T00:00:00+01:00" {
		t.Errorf("the last second of the day: %q until %s", w, at)
	}
	b.clk.Set(instant(t, "2026-12-31T00:00:00+01:00"))
	b.expect("Thursday", "ci", map[string]float64{"daily": 0, "weekly": 0.25, "monthly": 0.1})
	if w, _ := b.exhausted("ci"); w != "" {
		t.Errorf("still refused on the next day: %s", w)
	}
	b.Charge(ctx, "ci", "EUR", 1)
	// The month and the year end within the week, which goes on.
	b.clk.Set(instant(t, "2027-01-01T00:00:00+01:00"))
	b.expect("New Year's Day, a Friday", "ci", map[string]float64{"daily": 0, "weekly": 0.5, "monthly": 0})
	b.Charge(ctx, "ci", "EUR", 1)
	b.clk.Set(instant(t, "2027-01-03T12:00:00+01:00"))
	b.Charge(ctx, "ci", "EUR", 1)
	b.expect("Sunday", "ci", map[string]float64{"daily": 1, "weekly": 1, "monthly": 0.2})
	// Of the windows used up, the client waits for the last to begin again; both do on Monday.
	if w, at := b.exhausted("ci"); at != "2027-01-04T00:00:00+01:00" {
		t.Errorf("used up: %q until %s", w, at)
	}
	b.clk.Set(instant(t, "2027-01-04T00:00:00+01:00"))
	b.expect("Monday", "ci", map[string]float64{"daily": 0, "weekly": 0, "monthly": 0.2})
}

// TestExhaustedNamesTheLast: with a day and a month used up, coming back tomorrow is no use.
func TestExhaustedNamesTheLast(t *testing.T) {
	b := newBench(t, "2026-12-10T10:00:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": {Daily: config.Amounts{"EUR": 1}, Monthly: config.Amounts{"EUR": 1}}})
	b.Charge(ctx, "ci", "EUR", 1.04)
	b.expect("an overshoot", "ci", map[string]float64{"daily": 1.04, "monthly": 1.04})
	if w, at := b.exhausted("ci"); w != "monthly" || at != "2027-01-01T00:00:00Z" {
		t.Errorf("used up: %q until %s", w, at)
	}
}

// TestLimitsEdited: a limit is worked out from the amounts spent, so an edit applies at once, and one set later counts
// what was spent before it.
func TestLimitsEdited(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil) // a Wednesday
	b.limit(map[string]*config.SpendingLimits{"ci": nil})
	b.Charge(ctx, "ci", "EUR", 0.5)
	b.Charge(ctx, "ci", "GBP", 3)
	b.clk.Advance(24 * time.Hour)
	b.Charge(ctx, "ci", "EUR", 0.5)
	b.limit(map[string]*config.SpendingLimits{"ci": {Weekly: config.Amounts{"EUR": 1}}})
	b.expect("a weekly limit set on Thursday", "ci", map[string]float64{"weekly": 1})
	if u := b.Uses("ci")[0]; u.Spent["GBP"] != 3 {
		t.Errorf("what was spent in a currency the limit doesn't list isn't shown: %v", u.Spent)
	}
	if w, _ := b.exhausted("ci"); w != "weekly" {
		t.Errorf("used up: %q", w)
	}
	b.limit(map[string]*config.SpendingLimits{"ci": {Weekly: config.Amounts{"EUR": 2}}})
	b.expect("raised", "ci", map[string]float64{"weekly": 0.5})
	if w, _ := b.exhausted("ci"); w != "" {
		t.Errorf("still refused with the limit raised: %s", w)
	}
}

// TestReachedReportedOnce: one line per client, window and period; again once a raised limit is reached in its turn.
func TestReachedReportedOnce(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil)
	reached := func() int { return strings.Count(b.logs.String(), `msg="spending limit reached"`) }
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 1})})
	b.Charge(ctx, "ci", "EUR", 0.9)
	if reached() != 0 {
		t.Error("reported at 90%")
	}
	b.Charge(ctx, "ci", "EUR", 0.2)
	b.Charge(ctx, "ci", "EUR", 0.2)
	_, _ = b.exhausted("ci")
	if reached() != 1 || !strings.Contains(b.logs.String(), "client=ci window=daily used=1.1 resets=2026-12-31T00:00:00Z") {
		t.Errorf("reported %d times:\n%s", reached(), b.logs)
	}
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 2})})
	_, _ = b.exhausted("ci")
	b.Charge(ctx, "ci", "EUR", 1)
	if reached() != 2 {
		t.Errorf("a raised limit reached again: reported %d times", reached())
	}
	b.clk.Advance(24 * time.Hour)
	b.Charge(ctx, "ci", "EUR", 2)
	if reached() != 3 {
		t.Errorf("the next day: reported %d times", reached())
	}
	// A limit lowered under what's spent is reported by the first call it refuses.
	b.limit(map[string]*config.SpendingLimits{"ci": {Daily: config.Amounts{"EUR": 9}, Monthly: config.Amounts{"EUR": 1}}})
	_, _ = b.exhausted("ci")
	if reached() != 4 {
		t.Errorf("a lowered limit: reported %d times", reached())
	}
}

func TestUncounted(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 1}), "free": nil})
	for _, r := range observe.UncountedReasons {
		b.Uncounted(ctx, "ci", "EUR", r)
		b.Uncounted(ctx, "free", "EUR", r)
	}
	b.Uncounted(ctx, "ci", "USD", "no_price")
	b.expect("calls of unknown cost", "ci", map[string]float64{"daily": 0})
	if u := b.Uses("ci")[0]; u.Uncounted != 5 || len(u.Spent) != 0 {
		t.Errorf("uncounted %+v", u)
	}
	if n := b.obs.uncounted; n["ci no_price"] != 2 || n["ci call_failed"] != 1 || len(n) != len(observe.UncountedReasons) {
		t.Errorf("reported %v: every reason for the limited client, none for the other", n)
	}
}

// TestChargeTakesOnlyCosts: whatever a backend reports, spending never goes down, and stays a number.
func TestChargeTakesOnlyCosts(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 1})})
	b.Charge(ctx, "ci", "EUR", 0.5)
	for _, v := range []float64{0, -1, math.NaN(), math.Inf(-1)} {
		b.Charge(ctx, "ci", "EUR", v)
	}
	b.expect("after a zero, a negative cost and no number", "ci", map[string]float64{"daily": 0.5})
	b.Charge(ctx, "ci", "EUR", math.MaxFloat64)
	b.Charge(ctx, "ci", "EUR", math.MaxFloat64)
	if u := b.Uses("ci")[0]; math.IsInf(u.Used, 0) || math.IsInf(u.Spent["EUR"], 0) || u.Used < 1 {
		t.Errorf("past what a float holds: %+v", u)
	}
}

// TestCountedSince: in memory, a window that began before aigw did says since when it's counted.
func TestCountedSince(t *testing.T) {
	b := newBench(t, "2026-12-30T09:12:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": {Daily: config.Amounts{"EUR": 1}, Monthly: config.Amounts{"EUR": 1}}})
	for _, u := range b.Uses("ci") {
		if !u.CountedSince.Equal(instant(t, "2026-12-30T09:12:00Z")) {
			t.Errorf("%s counted since %v", u.Window, u.CountedSince)
		}
	}
	b.clk.Advance(24 * time.Hour)
	u := b.Uses("ci")
	if !u[0].CountedSince.IsZero() || u[1].CountedSince.IsZero() {
		t.Errorf("the next day: daily since %v, monthly since %v", u[0].CountedSince, u[1].CountedSince)
	}
	kept := newBench(t, "2026-12-30T09:12:00Z", "UTC", openStore(t, memory.Driver{Store: memory.New()}).Spending())
	kept.limits.Store(b.limits.Load())
	if u := kept.Uses("ci"); !u[0].CountedSince.IsZero() {
		t.Errorf("kept in a store: since %v", u[0].CountedSince)
	}
}

// TestConcurrentCharges: calls ending at once are all counted, and the limit's end is reported once.
func TestConcurrentCharges(t *testing.T) {
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", nil)
	b.limit(map[string]*config.SpendingLimits{"ci": daily(config.Amounts{"EUR": 50})})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 50 {
				_, _ = b.Exhausted(ctx, "ci", b.Ledger.limits("ci"))
				b.Charge(ctx, "ci", "EUR", 0.125)
				_ = b.Ratios()
			}
		})
	}
	wg.Wait()
	b.expect("1000 calls of 0.125", "ci", map[string]float64{"daily": 2.5})
	if n := strings.Count(b.logs.String(), `msg="spending limit reached"`); n != 1 {
		t.Errorf("reported %d times", n)
	}
	if r := b.Ratios(); len(r) != 1 || r[0] != (observe.SpendingRatio{Client: "ci", Window: "daily", Used: 2.5}) {
		t.Errorf("ratios %+v", r)
	}
}

func openStore(t *testing.T, d store.Driver) store.Store {
	t.Helper()
	s, _, err := d.Open(ctx, store.Options{Config: config.Default()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// counting counts the saves that reach a store.
type counting struct {
	store.Spending
	saves int
	rows  int
}

func (c *counting) Save(ctx context.Context, days []store.SpendingDay, before string) error {
	c.saves++
	c.rows += len(days)
	return c.Spending.Save(ctx, days, before)
}

// TestKept: what's saved comes back after a restart, other instances' spending counts too, and days no window can
// count are forgotten.
func TestKept(t *testing.T) {
	c := &counting{Spending: openStore(t, memory.Driver{Store: memory.New()}).Spending()}
	b := newBench(t, "2026-11-30T10:00:00Z", "UTC", c) // a Monday
	b.limit(map[string]*config.SpendingLimits{"ci": {Daily: config.Amounts{"EUR": 1}, Weekly: config.Amounts{"EUR": 2}, Monthly: config.Amounts{"EUR": 4}}})
	if err := b.Load(ctx); err != nil {
		t.Fatal(err)
	}
	b.Charge(ctx, "ci", "EUR", 1)
	b.Charge(ctx, "gone", "EUR", 1)
	b.Uncounted(ctx, "ci", "EUR", "no_price")
	if err := b.Save(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Save(ctx); err != nil || c.saves != 1 || c.rows != 2 {
		t.Errorf("a save with nothing to do: %v; %d saves of %d rows", err, c.saves, c.rows)
	}
	b.clk.Set(instant(t, "2026-12-01T10:00:00Z"))
	b.Charge(ctx, "ci", "EUR", 0.5)
	b.FinalSave(ctx)
	if err := c.Spending.Save(ctx, []store.SpendingDay{{Instance: "other", Client: "ci", Day: "2026-12-01", Currency: "EUR", Amount: 0.25}}, ""); err != nil {
		t.Fatal(err)
	}
	b = b.restart(c)
	b.expect("after a restart", "ci", map[string]float64{"daily": 0.75, "weekly": 0.875, "monthly": 0.1875})
	if u := b.Uses("ci"); u[1].Uncounted != 1 || u[0].Uncounted != 0 {
		t.Errorf("uncounted calls after a restart: %+v", u)
	}
	// This instance goes on from its own total, not from the sum: saved again, nothing counts twice.
	b.Charge(ctx, "ci", "EUR", 0.25)
	b.FinalSave(ctx)
	b = b.restart(c)
	b.expect("after another", "ci", map[string]float64{"daily": 1, "weekly": 1, "monthly": 0.25})
	// The week from 30 November is over: its first day goes, from memory and the store, with nothing new to save.
	b.clk.Set(instant(t, "2026-12-07T00:00:00Z"))
	if err := b.Save(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, _ := c.Load(ctx, ""); len(kept) != 2 || kept[0].Day != "2026-12-01" {
		t.Errorf("kept on 7 December: %+v", kept)
	}
	if b.accounts["gone"] != nil {
		t.Error("a client whose days are all forgotten is still in memory")
	}
	b.expect("in December", "ci", map[string]float64{"daily": 0, "weekly": 0, "monthly": 0.25})
}

// TestSaveFails: a store that fails loses nothing: the amounts wait, and after an outage every day is saved again.
func TestSaveFails(t *testing.T) {
	mem := memory.New()
	f := &storetest.Faulty{Driver: memory.Driver{Store: mem}}
	s := openStore(t, f).Spending()
	b := newBench(t, "2026-12-29T10:00:00Z", "UTC", s)
	b.limit(map[string]*config.SpendingLimits{"ci": {Monthly: config.Amounts{"EUR": 10}}})
	b.Charge(ctx, "ci", "EUR", 1)
	b.FinalSave(ctx)
	b.clk.Advance(24 * time.Hour)
	f.FailSpendingSaves(errors.New("disk full"))
	b.Charge(ctx, "ci", "EUR", 1)
	b.Charge(ctx, "batch", "EUR", 1)
	for range 3 {
		if err := b.Save(ctx); err == nil {
			t.Fatal("a failing save succeeded")
		}
	}
	if b.obs.unsaved != 2 || strings.Count(b.logs.String(), "saving client spending failed") != 1 {
		t.Errorf("%d clients unsaved; logs:\n%s", b.obs.unsaved, b.logs)
	}
	b.expect("while saves fail", "ci", map[string]float64{"monthly": 0.2})
	f.FailSpendingSaves(nil)
	// The store comes back without what it had.
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	b.Resave()
	if err := b.Save(ctx); err != nil {
		t.Fatal(err)
	}
	if b.obs.unsaved != 0 || !strings.Contains(b.logs.String(), "saving client spending works again") {
		t.Errorf("recovered: %d clients unsaved; logs:\n%s", b.obs.unsaved, b.logs)
	}
	b.restart(s).expect("after a restart", "ci", map[string]float64{"monthly": 0.2})
}

// TestLoadRefusesWhatItCantRead: starting from less than was spent would lift limits, so a ledger that can't be read
// is an error.
func TestLoadRefusesWhatItCantRead(t *testing.T) {
	f := &storetest.Faulty{Driver: memory.Driver{Store: memory.New()}}
	s := openStore(t, f).Spending()
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", s)
	f.FailSpendingLoads(errors.New("damaged"))
	if err := b.Load(ctx); err == nil {
		t.Error("a store that can't be read loaded")
	}
	f.FailSpendingLoads(nil)
	for _, d := range []store.SpendingDay{
		{Day: "2026-12-30", Amount: math.NaN()},
		{Day: "2026-12-30", Amount: -1},
		{Day: "2026-12-30", Amount: math.Inf(1)},
		{Day: "2026-12-30", Uncounted: -1},
		{Day: "someday", Amount: 1},
	} {
		d.Instance, d.Client, d.Currency = "default", "ci", "EUR"
		_ = s.Clear(ctx)
		if err := s.Save(ctx, []store.SpendingDay{d}, ""); err != nil {
			t.Fatal(err)
		}
		if err := b.Load(ctx); err == nil || !strings.Contains(err.Error(), "client ci's spending") {
			t.Errorf("%+v loaded: %v", d, err)
		}
	}
}

// TestPersist saves on its own until it's stopped.
func TestPersist(t *testing.T) {
	c := &counting{Spending: openStore(t, memory.Driver{Store: memory.New()}).Spending()}
	b := newBench(t, "2026-12-30T10:00:00Z", "UTC", c)
	b.o.Clock = clock.Real{}
	b.o.Config.Store.Spending.FlushInterval = config.Duration(time.Millisecond)
	b.Charge(ctx, "ci", "EUR", 1)
	pctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { b.Persist(pctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if kept, _ := c.Load(ctx, ""); len(kept) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was saved")
		}
	}
	stop()
	<-done
}
