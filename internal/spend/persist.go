package spend

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/store"
)

// Keeping the ledger across restarts (store.spending): what changed is saved behind, every
// store.spending.flush_interval, as each day's totals, and loaded at startup. The gateway never waits for a save.

// instance is the name this aigw's spending is kept under. A client's spending is every instance's together.
func (l *Ledger) instance() string { return l.o.Config.Store.Live.Instance }

// Load brings back what the store keeps, before anything is served. What it can't read is an error, never left out:
// a limit would quietly start from less than was spent.
func (l *Ledger) Load(ctx context.Context) error {
	if l.o.Store == nil {
		return nil
	}
	first := dayKey(oldest(l.cal.date(l.o.Clock.Now())))
	kept, err := l.o.Store.Load(ctx, first)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.oldest = first
	for _, k := range kept {
		if math.IsNaN(k.Amount) || math.IsInf(k.Amount, 0) || k.Amount < 0 || k.Uncounted < 0 {
			return fmt.Errorf("client %s's spending on %s can't be read: %v %s, %d calls of unknown cost", k.Client, k.Day, k.Amount, k.Currency, k.Uncounted)
		}
		if _, err := time.Parse(time.DateOnly, k.Day); err != nil {
			return fmt.Errorf("client %s's spending is kept for %q, which isn't a day", k.Client, k.Day)
		}
		d := l.dayOf(k.Client, k.Day)
		part := d.others
		if k.Instance == l.instance() {
			part = d.own
		}
		part[k.Currency] = part[k.Currency].plus(entry{k.Amount, k.Uncounted})
	}
	l.log.InfoContext(ctx, "client spending loaded", "clients", len(l.accounts), "from", first)
	return nil
}

// Persist saves what changed every store.spending.flush_interval, until ctx is done.
func (l *Ledger) Persist(ctx context.Context) {
	if l.o.Store == nil {
		return
	}
	for l.o.Clock.Sleep(ctx, l.o.Config.Store.Spending.FlushInterval.D()) == nil {
		// A save under way when aigw stops runs to its end, within store.timeout, rather than failing half way. A failure
		// is counted, logged and retried by the next save.
		_ = l.Save(context.WithoutCancel(ctx))
	}
}

// Save writes the days that changed since the last save, and has the store forget the days no window can count any
// more. With neither to do, it leaves the store alone. A failed save keeps everything for the next.
func (l *Ledger) Save(ctx context.Context) error {
	if l.o.Store == nil {
		return nil
	}
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	today := l.cal.date(l.o.Clock.Now())
	first := dayKey(oldest(today))
	l.mu.Lock()
	l.prune(today)
	var rows []store.SpendingDay
	var saving []*day
	clients := 0
	for name, a := range l.accounts {
		before := len(saving)
		for key, d := range a.days {
			if !d.dirty {
				continue
			}
			d.dirty = false
			saving = append(saving, d)
			for currency, e := range d.own {
				rows = append(rows, store.SpendingDay{
					Instance: l.instance(), Client: name, Day: key, Currency: currency, Amount: e.amount, Uncounted: e.uncounted,
				})
			}
		}
		if len(saving) > before {
			clients++
		}
	}
	l.mu.Unlock()
	if len(rows) == 0 && l.pruned == first {
		return nil
	}
	if err := l.o.Store.Save(ctx, rows, first); err != nil {
		l.mu.Lock()
		for _, d := range saving {
			d.dirty = true
		}
		l.mu.Unlock()
		l.obs.SpendingUnsaved(clients)
		l.failed++
		if !l.failing {
			l.failing = true
			l.log.Warn("saving client spending failed; retrying at each flush", "err", err, "clients", clients)
		}
		return err
	}
	l.pruned = first
	l.obs.SpendingUnsaved(0)
	if l.failing {
		l.log.Log(ctx, logging.LevelNotice, "saving client spending works again", "failed_saves", l.failed)
		l.failing, l.failed = false, 0
	}
	return nil
}

// Resave has the next save write every day in memory again, for a store that's back after being down: whatever it
// lost meanwhile, it gets again.
func (l *Ledger) Resave() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.accounts {
		for _, d := range a.days {
			d.dirty = len(d.own) > 0
		}
	}
}

// FinalSave is the last save, at shutdown, once the server has stopped and every request has ended.
func (l *Ledger) FinalSave(ctx context.Context) {
	if err := l.Save(ctx); err != nil {
		l.log.Error("client spending wasn't saved at shutdown: after a restart, limits won't count what was spent since the last save", "err", err)
	}
}
