package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
)

// ErrUnavailable is what aigw says while its store is down; the error it wraps says why.
var ErrUnavailable = errors.New("aigw's store is unavailable")

// Health watches the store with a ping every store.ping_interval: a small write, so it fails when the store can't
// commit, not only when it can't be read. One failed ping is enough to mark the store down (how long a failure must
// last before an orchestrator acts is the probes' own setting); the next successful one marks it up again, with no
// restart. While it's down, Err says why, and aigw refuses everything but the web UI.
type Health struct {
	s        Store
	in       *instrument
	interval time.Duration
	timeout  time.Duration
	obs      observe.Store
	clk      clock.Clock
	log      *slog.Logger
	onChange func(up bool)
	kick     chan struct{}

	// down is nil while the store is up, else why it's down: read on every request, so it's atomic.
	down atomic.Pointer[error]
	// pinging is set while a ping runs; one that outlives its timeout keeps it set until it returns, and no other
	// starts meanwhile, so a hung store can't pile pings up.
	pinging atomic.Bool

	mu    sync.Mutex
	since time.Time
	// beforeUp runs before a store that was down is marked up again: aigw reloads what it serves from the store.
	beforeUp func(ctx context.Context) error
}

// BeforeUp sets what must succeed before a store that was down is up again, such as reloading the clients: until it
// does, the store stays down. It's set once, before Run.
func (h *Health) BeforeUp(f func(ctx context.Context) error) { h.beforeUp = f }

func newHealth(s Store, in *instrument, interval, timeout time.Duration, obs observe.Store, clk clock.Clock, log *slog.Logger, onChange func(bool)) *Health {
	h := &Health{
		s: s, in: in, interval: interval, timeout: timeout, obs: obs, clk: clk, log: logging.Or(log), onChange: onChange,
		kick: make(chan struct{}, 1), since: clk.Now(),
	}
	obs.StoreState(observe.StoreState{Up: true, Since: h.since})
	return h
}

// Err is nil while the store is up, else an error wrapping ErrUnavailable that says why it's down. It's cheap: every
// request asks.
func (h *Health) Err() error {
	if e := h.down.Load(); e != nil {
		return *e
	}
	return nil
}

// Kick asks for a ping now instead of at the next interval.
func (h *Health) Kick() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// Run pings every store.ping_interval, and at once when kicked, until ctx is done.
func (h *Health) Run(ctx context.Context) {
	for {
		wctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-h.kick:
				cancel()
			case <-wctx.Done():
			}
		}()
		_ = h.clk.Sleep(wctx, h.interval)
		cancel()
		if ctx.Err() != nil {
			return
		}
		_ = h.Check(ctx) // its outcome is in the state Err reports
	}
}

type pingDone struct {
	res PingResult
	err error
}

// Check pings the store once and updates its state: up after a successful ping, down after a failed one, or one that
// hasn't answered within store.ping_timeout. A ping still running from before counts as failing without starting
// another. It returns the store's state as Err does.
func (h *Health) Check(ctx context.Context) error {
	if !h.pinging.CompareAndSwap(false, true) {
		h.obs.StoreOperation("ping", "timeout", 0)
		h.set(fmt.Errorf("%w: it still hasn't answered a ping that took longer than store.ping_timeout (%s)", ErrUnavailable, h.timeout))
		return h.Err()
	}
	pctx, cancel := context.WithTimeout(ctx, h.timeout)
	pctx, span := h.in.span(pctx, "ping", true)
	start := time.Now()
	done := make(chan pingDone, 1)
	go func() {
		defer h.pinging.Store(false)
		r, err := h.s.Ping(pctx)
		done <- pingDone{r, err}
	}()
	// The timeout is the wall clock's: a ping can block in the filesystem, past any context.
	timer := time.NewTimer(h.timeout)
	defer timer.Stop()
	var d pingDone
	select {
	case d = <-done:
	case <-timer.C:
		d.err = fmt.Errorf("it didn't answer a ping within store.ping_timeout (%s): %w", h.timeout, context.DeadlineExceeded)
	}
	cancel()
	outcome := Outcome(pctx, d.err)
	if errors.Is(d.err, context.DeadlineExceeded) {
		outcome = "timeout"
	}
	h.obs.StoreOperation("ping", outcome, time.Since(start))
	h.in.end(span, outcome)
	if d.err != nil {
		h.set(fmt.Errorf("%w: %w", ErrUnavailable, d.err))
		return h.Err()
	}
	h.obs.StorePinged(h.clk.Now(), d.res.Size)
	if h.down.Load() != nil && h.beforeUp != nil {
		if err := h.beforeUp(ctx); err != nil {
			h.set(fmt.Errorf("%w: it answers again, but reloading what aigw serves from it failed: %w", ErrUnavailable, err))
			return h.Err()
		}
	}
	h.set(nil)
	return nil
}

// set records the store's state, and on a change logs it, reports it and tells readiness.
func (h *Health) set(err error) {
	h.mu.Lock()
	was := h.down.Load()
	wasUp := was == nil
	if err == nil {
		h.down.Store(nil)
	} else {
		h.down.Store(&err)
	}
	if wasUp == (err == nil) {
		h.mu.Unlock()
		return
	}
	now := h.clk.Now()
	downFor := now.Sub(h.since)
	h.since = now
	st := observe.StoreState{Up: err == nil, Since: now}
	if err != nil {
		st.Err = err.Error()
	}
	h.mu.Unlock()
	if err != nil {
		h.log.Error("store unavailable: refusing requests", "err", err)
	} else {
		h.log.Log(context.Background(), logging.LevelNotice, "store available again: serving requests", "down_for", downFor)
	}
	h.obs.StoreState(st)
	if h.onChange != nil {
		h.onChange(err == nil)
	}
}
