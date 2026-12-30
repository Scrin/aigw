// Package spend is the ledger of what clients spend: for each client, the amount per day and currency. Weeks and
// months are sums of days, so nothing has to be reset on time: a new day simply has nothing spent in it. The gateway
// asks it whether a client's limit is used up and tells it what each call cost, and the metrics and the web UI read
// how much of each limit is used.
//
// The ledger lives in memory, and works the same with and without a store. With one (store.spending), it's loaded at
// startup and saved behind, so limits hold across restarts; without one, a restart starts every client from zero.
package spend

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
)

// Options are what the ledger needs.
type Options struct {
	Config *config.Config
	// Clients is the set of clients in force, for the limits they have now.
	Clients  func() *config.ClientSet
	Clock    clock.Clock
	Observer observe.Spending
	// Store keeps the ledger across restarts (store.spending); nil keeps it in memory only.
	Store store.Spending
	Log   *slog.Logger
}

// Ledger is what clients spent. Its methods are safe for concurrent use.
type Ledger struct {
	o   Options
	cal calendar
	obs observe.Spending
	log *slog.Logger
	// since is when the ledger began counting, when nothing from before is known: it isn't kept in a store.
	since time.Time

	// saveMu keeps to one save at a time.
	saveMu sync.Mutex
	// pruned is the first day the store was last told to keep. Under saveMu.
	pruned string
	// failing is set while saves fail, and failed counts them. Under saveMu.
	failing bool
	failed  int

	mu       sync.Mutex
	accounts map[string]*account
	// oldest is the first day kept in memory.
	oldest string
}

// account is one client's spending, by day.
type account struct {
	days map[string]*day
	// reached are the windows whose limit was reported as used up, each with the first day of the period it was
	// reported for, so it's reported once.
	reached map[string]string
}

// day is one client's spending on one day, by currency: what this instance counted, and what others did.
type day struct {
	own, others map[string]entry
	// dirty marks a day whose own spending changed since it was last saved.
	dirty bool
}

type entry struct {
	amount float64
	// uncounted is how many calls had a cost that isn't known, which amount leaves out.
	uncounted int64
}

func (e entry) plus(o entry) entry {
	return entry{amount: min(e.amount+o.amount, math.MaxFloat64), uncounted: e.uncounted + o.uncounted}
}

// New makes an empty ledger.
func New(o Options) *Ledger {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	return &Ledger{
		o: o, cal: calendar{o.Config.Limits.Location()}, obs: o.Observer, log: logging.Or(o.Log), since: o.Clock.Now(),
		accounts: map[string]*account{},
	}
}

// dayOf finds a client's day, making it when it's new. Under l.mu.
func (l *Ledger) dayOf(client, key string) *day {
	a := l.accounts[client]
	if a == nil {
		a = &account{days: map[string]*day{}, reached: map[string]string{}}
		l.accounts[client] = a
	}
	d := a.days[key]
	if d == nil {
		d = &day{own: map[string]entry{}, others: map[string]entry{}}
		a.days[key] = d
	}
	return d
}

// prune drops the days no window can count any more, and the clients left without any. Under l.mu.
func (l *Ledger) prune(today time.Time) {
	first := dayKey(oldest(today))
	if first == l.oldest {
		return
	}
	l.oldest = first
	for name, a := range l.accounts {
		maps.DeleteFunc(a.days, func(key string, _ *day) bool { return key < first })
		if len(a.days) == 0 {
			delete(l.accounts, name)
		}
	}
}

// sum adds up a client's spending over the days of a period up to today. Under l.mu.
func (a *account) sum(p period, today string) map[string]entry {
	out := map[string]entry{}
	if a == nil {
		return out
	}
	first := dayKey(p.first)
	for key, d := range a.days {
		if key < first || key > today {
			continue
		}
		for _, part := range []map[string]entry{d.own, d.others} {
			for currency, e := range part {
				out[currency] = out[currency].plus(e)
			}
		}
	}
	return out
}

func amounts(m map[string]entry) map[string]float64 {
	out := make(map[string]float64, len(m))
	for currency, e := range m {
		if e.amount > 0 {
			// Days are added up in no particular order, which can change a sum's last digit; rounded, it reads the same.
			out[currency] = config.RoundAmount(e.amount)
		}
	}
	return out
}

// reached is a limit found used up for the first time in its period.
type reached struct {
	window string
	used   float64
	next   time.Time
}

// review works out which of a client's windows are used up today, and which of those weren't reported yet. Under l.mu.
func (l *Ledger) review(client string, limits *config.SpendingLimits, today time.Time) (up []reached, news []reached) {
	a := l.accounts[client]
	if a == nil {
		return nil, nil
	}
	for _, w := range limits.Windows() {
		p := periodOf(w.Window, today)
		used := w.Limit.Used(amounts(a.sum(p, dayKey(today))))
		if used < 1 {
			// Not used up, or no longer: its limit was raised. The next time it is counts as news.
			delete(a.reached, w.Window)
			continue
		}
		r := reached{w.Window, used, p.next}
		up = append(up, r)
		if first := dayKey(p.first); a.reached[w.Window] != first {
			a.reached[w.Window] = first
			news = append(news, r)
		}
	}
	return up, news
}

func (l *Ledger) report(ctx context.Context, client string, news []reached) {
	for _, r := range news {
		l.log.Log(ctx, logging.LevelNotice, "spending limit reached", "client", client, "window", r.window, "used", r.used,
			"resets", l.cal.begins(r.next).Format(time.RFC3339))
	}
}

// Exhausted is the window of a client's limits that's used up, and when it begins again; "" when none is. When several
// are, it's the one that begins again last: the client can't spend before that.
func (l *Ledger) Exhausted(ctx context.Context, client string, limits *config.SpendingLimits) (window string, resets time.Time) {
	if limits == nil {
		return "", time.Time{}
	}
	today := l.cal.date(l.o.Clock.Now())
	l.mu.Lock()
	up, news := l.review(client, limits, today)
	l.mu.Unlock()
	l.report(ctx, client, news)
	if len(up) == 0 {
		return "", time.Time{}
	}
	last := slices.MaxFunc(up, func(a, b reached) int { return a.next.Compare(b.next) })
	return last.window, l.cal.begins(last.next)
}

// limits are a client's limits now; nil is none.
func (l *Ledger) limits(client string) *config.SpendingLimits {
	s, _ := l.o.Clients().Settings(client)
	return s.Spending
}

// add adds to what a client spent today.
func (l *Ledger) add(ctx context.Context, client, currency string, e entry) {
	limits := l.limits(client)
	today := l.cal.date(l.o.Clock.Now())
	l.mu.Lock()
	l.prune(today)
	d := l.dayOf(client, dayKey(today))
	d.own[currency] = d.own[currency].plus(e)
	d.dirty = true
	_, news := l.review(client, limits, today)
	l.mu.Unlock()
	l.report(ctx, client, news)
}

// Charge adds a call's cost to what its client spent. It counts on the day the call ends, and whether the client has
// a limit or not, so one set later counts what was spent before.
func (l *Ledger) Charge(ctx context.Context, client, currency string, amount float64) {
	if !(amount > 0) { // nothing to add; and never less, or what isn't a number, whatever a backend reports
		return
	}
	l.add(ctx, client, currency, entry{amount: amount})
}

// Uncounted records a call whose cost isn't known, for one of observe.UncountedReasons. It counts as nothing against
// a limit, but shows beside it.
func (l *Ledger) Uncounted(ctx context.Context, client, currency, reason string) {
	l.add(ctx, client, currency, entry{uncounted: 1})
	if l.limits(client) != nil {
		l.obs.SpendingUncounted(client, reason)
	}
}

// Use is how much of one window's limit a client has used.
type Use struct {
	Window string
	// Used is the part of the limit that's used, 1 being all of it; more after an overshoot.
	Used float64
	// Spent is what was spent in the window by currency, currencies the limit doesn't list included.
	Spent map[string]float64
	// Uncounted is how many calls had a cost that isn't known.
	Uncounted int64
	// Began is when the window began, and Resets when the next one does.
	Began, Resets time.Time
	// CountedSince is set when counting began after the window did, so what was spent before is missing: the ledger
	// isn't kept, and aigw started then.
	CountedSince time.Time
}

// Uses is how much of each of a client's limits is used now, the shortest window first; nil without a limit.
func (l *Ledger) Uses(client string) []Use {
	windows := l.limits(client).Windows()
	if len(windows) == 0 {
		return nil
	}
	today := l.cal.date(l.o.Clock.Now())
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Use, 0, len(windows))
	for _, w := range windows {
		p := periodOf(w.Window, today)
		sum := l.accounts[client].sum(p, dayKey(today))
		u := Use{Window: w.Window, Spent: amounts(sum), Began: l.cal.begins(p.first), Resets: l.cal.begins(p.next)}
		u.Used = w.Limit.Used(u.Spent)
		for _, e := range sum {
			u.Uncounted += e.uncounted
		}
		if l.o.Store == nil && l.since.After(u.Began) {
			u.CountedSince = l.since
		}
		out = append(out, u)
	}
	return out
}

// Ratios is how much of every limit is used now, for the metrics to read at each scrape.
func (l *Ledger) Ratios() []observe.SpendingRatio {
	var out []observe.SpendingRatio
	for _, c := range l.o.Clients().Clients {
		for _, u := range l.Uses(c.Name) {
			out = append(out, observe.SpendingRatio{Client: c.Name, Window: u.Window, Used: u.Used})
		}
	}
	return out
}
