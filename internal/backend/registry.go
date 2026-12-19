package backend

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
)

// State is what aigw knows of one backend's models: a snapshot, never changed once published.
type State struct {
	// Ready is set once the first poll succeeded, or from the start for a static list. Until then requests for the
	// backend's models get 503.
	Ready bool
	// Up is set when the last poll succeeded.
	Up bool
	// Models are the filtered models, by ID; List the same, sorted.
	Models map[string]api.ModelInfo
	List   []api.ModelInfo
	// LastSuccess is when the last poll succeeded.
	LastSuccess time.Time
	// Static is set for a backend with discovery off.
	Static bool
	// ForwardUnknown passes models that aren't listed through to the backend, when the filter lets them through.
	ForwardUnknown bool
	// Include and Exclude are the backend's filter (discovery.include and exclude): the models it serves, in every
	// mode. A discovered list is filtered before it's published; a forwarded name is checked against them.
	Include, Exclude []string
}

// Has reports whether the backend lists a model.
func (s *State) Has(model string) bool { _, ok := s.Models[model]; return ok }

// Serves reports whether a request for a model would reach the backend: the backend lists it, or forwards models it
// doesn't list and its filter lets this one through. A model it doesn't serve doesn't exist.
func (s *State) Serves(model string) bool {
	return s.Has(model) || (s.ForwardUnknown && config.Listed(s.Include, s.Exclude, model))
}

// Registry holds every backend's state.
type Registry struct {
	mu     sync.Mutex
	states map[string]*atomic.Pointer[State]
	order  []string
}

// NewRegistry starts every backend's state: static lists ready, discovered ones waiting for their first poll.
func NewRegistry(cfg *config.Config) *Registry {
	r := &Registry{states: map[string]*atomic.Pointer[State]{}}
	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		s := cfg.Settings(b)
		st := &State{
			Models: map[string]api.ModelInfo{}, ForwardUnknown: s.ForwardUnknown, Static: !s.DiscoveryEnabled,
			Include: s.Include, Exclude: s.Exclude,
		}
		if !s.DiscoveryEnabled {
			st.Ready, st.Up = true, true
			for _, m := range s.Models {
				info := api.ModelInfo{ID: m}
				st.Models[m] = info
				st.List = append(st.List, info)
			}
			slices.SortFunc(st.List, func(a, b api.ModelInfo) int { return compare(a.ID, b.ID) })
		}
		p := &atomic.Pointer[State]{}
		p.Store(st)
		r.states[b.Name] = p
		r.order = append(r.order, b.Name)
	}
	return r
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

// Get returns a backend's state.
func (r *Registry) Get(name string) (*State, bool) {
	p, ok := r.states[name]
	if !ok {
		return nil, false
	}
	return p.Load(), true
}

// Names are the backends, in config order.
func (r *Registry) Names() []string { return r.order }

// Change is what one poll changed.
type Change struct {
	Added, Removed int
	BecameReady    bool
	WentDown       bool
	CameBack       bool
}

// Update publishes a poll's result: the filtered models on success, or the backend marked down on failure, keeping
// its last good list.
func (r *Registry) Update(name string, models []api.ModelInfo, ok bool, at time.Time) (*State, Change) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.states[name]
	old := p.Load()
	next := *old
	var ch Change
	if !ok {
		next.Up = false
		ch.WentDown = old.Up
		p.Store(&next)
		return &next, ch
	}
	next.Models = make(map[string]api.ModelInfo, len(models))
	next.List = make([]api.ModelInfo, 0, len(models))
	for _, m := range models {
		if _, dup := next.Models[m.ID]; dup {
			continue
		}
		next.Models[m.ID] = m
		next.List = append(next.List, m)
		if !old.Has(m.ID) {
			ch.Added++
		}
	}
	for id := range old.Models {
		if _, still := next.Models[id]; !still {
			ch.Removed++
		}
	}
	slices.SortFunc(next.List, func(a, b api.ModelInfo) int { return compare(a.ID, b.ID) })
	ch.BecameReady = !old.Ready
	ch.CameBack = old.Ready && !old.Up
	next.Ready, next.Up, next.LastSuccess = true, true, at
	p.Store(&next)
	return &next, ch
}

// Ready reports whether aigw is ready by a readiness rule.
func (r *Registry) Ready(rule string) bool {
	switch rule {
	case config.ReadyAlways:
		return true
	case config.ReadyAllBackends:
		for _, n := range r.order {
			if s, _ := r.Get(n); !s.Ready {
				return false
			}
		}
		return len(r.order) > 0
	default:
		for _, n := range r.order {
			if s, _ := r.Get(n); s.Ready {
				return true
			}
		}
		return false
	}
}
