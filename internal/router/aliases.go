package router

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
)

// AliasWatch follows whether each alias's target would route, as discovery changes what its backend lists: it
// reports aigw_alias_target_available and logs a target going missing or coming back.
type AliasWatch struct {
	router    *Router
	obs       observe.Aliases
	log       *slog.Logger
	byBackend map[string][]string // alias names by their target's backend, in config order

	mu        sync.Mutex
	available map[string]bool // by alias, as last reported
	ready     map[string]bool // by backend: whether it had been ready at its last evaluation
}

// NewAliasWatch watches the aliases' targets through r, reporting to obs and logging to log (discovery's logger:
// the watch runs on the discovery path).
func NewAliasWatch(r *Router, aliases []config.Alias, obs observe.Aliases, log *slog.Logger) *AliasWatch {
	w := &AliasWatch{
		router: r, obs: obs, log: logging.Or(log), byBackend: map[string][]string{},
		available: map[string]bool{}, ready: map[string]bool{},
	}
	for _, a := range aliases {
		t := r.Aliases[a.Name]
		w.byBackend[t.Backend] = append(w.byBackend[t.Backend], a.Name)
	}
	return w
}

// Start reports every alias as it stands before discovery runs: a static or forwarding backend's targets route from
// the start, a discovered backend's don't until its first poll succeeds. Nothing is logged: there's no change yet.
func (w *AliasWatch) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for b, names := range w.byBackend {
		st, ok := w.router.States.Get(b)
		w.ready[b] = ok && st.Ready
		for _, name := range names {
			avail := w.router.Available(w.router.Aliases[name])
			w.available[name] = avail
			w.obs.AliasTarget(name, b, avail)
		}
	}
}

// Polled re-evaluates the aliases on a backend after a poll published its result. It returns how many of their
// targets don't route, and whether any alias targets the backend at all, for the poll's span. A target missing from a
// backend's first successful poll, or vanishing later, is a WARN; one coming back is a NOTICE.
func (w *AliasWatch) Polled(ctx context.Context, backendName string) (missing int, watched bool) {
	names := w.byBackend[backendName]
	if len(names) == 0 {
		return 0, false
	}
	st, _ := w.router.States.Get(backendName)
	w.mu.Lock()
	defer w.mu.Unlock()
	wasReady := w.ready[backendName]
	nowReady := st != nil && st.Ready
	w.ready[backendName] = nowReady
	for _, name := range names {
		t := w.router.Aliases[name]
		avail := w.router.Available(t)
		prev := w.available[name]
		w.available[name] = avail
		w.obs.AliasTarget(name, backendName, avail)
		if !avail {
			missing++
		}
		switch {
		case !nowReady:
			// The backend isn't ready: its own state and logs say so.
		case !avail && (prev || !wasReady):
			w.log.WarnContext(ctx, "alias target missing", "alias", name, "target", t.ID(), "backend", backendName)
		case avail && !prev && wasReady:
			w.log.Log(ctx, logging.LevelNotice, "alias target back", "alias", name, "target", t.ID(), "backend", backendName)
		}
	}
	return missing, true
}
