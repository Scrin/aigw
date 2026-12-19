// Package router turns a model a client names into a route: the backend and the model as the backend knows it. It
// applies the client's restriction, its backends and its models, so a refused backend or model can't be told apart
// from one that doesn't exist; and it lists the models a client sees.
package router

import (
	"strings"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/config"
)

// The reasons a model doesn't route, as aigw_request_rejections_total labels them.
const (
	ReasonBadModel           = "bad_model"
	ReasonUnknownBackend     = "unknown_backend"
	ReasonBackendNotAllowed  = "backend_not_allowed"
	ReasonBackendUnavailable = "backend_unavailable"
	ReasonUnknownModel       = "unknown_model"
	ReasonModelNotAllowed    = "model_not_allowed"
)

// Route is where a request goes.
type Route struct {
	Backend string
	// Model is the model as the backend knows it.
	Model string
	// Forwarded is set for a model the backend doesn't list, passed through by unknown_models: forward.
	Forwarded bool
	// Alias is the alias the request named, or "" for a direct name. An alias's Backend and Model are its target's,
	// set even when the route is refused.
	Alias string
}

// ID is the route's model as <backend>/<model>, the name observability records whatever name the client used, or ""
// when the name didn't resolve to a backend.
func (r Route) ID() string {
	if r.Backend == "" {
		return ""
	}
	return r.Backend + "/" + r.Model
}

// Target is where an alias points.
type Target struct {
	Backend, Model string
}

// ID is the target as <backend>/<model>.
func (t Target) ID() string { return t.Backend + "/" + t.Model }

// Targets maps each alias to its target. The config is validated, so every target splits.
func Targets(aliases []config.Alias) map[string]Target {
	out := make(map[string]Target, len(aliases))
	for _, a := range aliases {
		b, m, _ := a.Split()
		out[a.Name] = Target{Backend: b, Model: m}
	}
	return out
}

// States are the backends' states, as the registry keeps them.
type States interface {
	Get(name string) (*backend.State, bool)
	// Names are the backends, in config order.
	Names() []string
}

// Router resolves models.
type Router struct {
	States States
	// Default is the backend for model names without a prefix, or "".
	Default string
	// Aliases are the aliases' targets, by alias name; AliasOrder their names in config order, as model lists show them.
	Aliases    map[string]Target
	AliasOrder []string
}

// New is the router for a config's default backend and aliases, over the backends' states.
func New(states States, cfg *config.Config) *Router {
	r := &Router{States: states, Default: cfg.Routing.DefaultBackend, Aliases: Targets(cfg.Aliases)}
	for _, a := range cfg.Aliases {
		r.AliasOrder = append(r.AliasOrder, a.Name)
	}
	return r
}

// Split splits a model on its first '/' into backend and backend model. A name without '/' goes to the default
// backend, when there is one.
func (r *Router) Split(model string) (backendName, backendModel string, ok bool) {
	b, m, found := strings.Cut(model, "/")
	if !found {
		if r.Default == "" || model == "" {
			return "", "", false
		}
		return r.Default, model, true
	}
	if b == "" || m == "" {
		return "", "", false
	}
	return b, m, true
}

// Resolve routes a model for a client with the given access (the zero Access allows everything). An alias is looked
// up first, then the name is split. The checks run in an order that keeps a refused backend or model from showing:
// unknown or not allowed backend first, then readiness, then whether the model exists, then whether the client may use
// it. So a refused model gets the answer a missing one does, the 503 of a backend not yet ready included. A refused
// route still names its backend and model once the name resolved to them, so the refusal is recorded against the real
// model.
//
// An alias whose target the client may not use is invisible to it: the name resolves as if there were no such alias,
// so the answer can't tell the client the alias exists.
func (r *Router) Resolve(model string, access config.Access) (Route, string) {
	var route Route
	if t, ok := r.Aliases[model]; ok && access.Allows(t.Backend, t.Model) {
		route = Route{Backend: t.Backend, Model: t.Model, Alias: model}
	} else {
		b, m, ok := r.Split(model)
		if !ok {
			return Route{}, ReasonBadModel
		}
		route = Route{Backend: b, Model: m}
	}
	st, exists := r.States.Get(route.Backend)
	if !exists {
		return Route{Alias: route.Alias}, ReasonUnknownBackend
	}
	if !access.AllowsBackend(route.Backend) {
		return route, ReasonBackendNotAllowed
	}
	if !st.Ready {
		return route, ReasonBackendUnavailable
	}
	if !st.Serves(route.Model) {
		return route, ReasonUnknownModel
	}
	if !access.AllowsModel(route.Backend, route.Model) {
		return route, ReasonModelNotAllowed
	}
	route.Forwarded = !st.Has(route.Model)
	return route, ""
}

// Available reports whether a request for a target would route now, leaving any client's restriction aside: its
// backend is ready and serves the model, listed or forwarded.
func (r *Router) Available(t Target) bool {
	st, ok := r.States.Get(t.Backend)
	return ok && st.Ready && st.Serves(t.Model)
}

// Entry is a model as a client's list shows it: an alias, or a backend's model under <backend>/<model>.
type Entry struct {
	// ID is the name the client sees.
	ID string
	// Backend and Model are where it routes, the model as the backend knows it.
	Backend, Model string
	// Alias is set for an alias.
	Alias bool
	// Info is what the backend lists of the model: empty for an alias's forwarded target it doesn't list.
	Info api.ModelInfo
}

// Visible is what a client with the given access sees in its model list: first the aliases, in config order, each
// exactly when a request naming it would route for the client, then every backend's listed models the client may use,
// in config order. The model list and the web UI's preview both list through it, so the preview shows what the list
// would.
func (r *Router) Visible(access config.Access) []Entry {
	var out []Entry
	for _, name := range r.AliasOrder {
		t := r.Aliases[name]
		if !access.Allows(t.Backend, t.Model) || !r.Available(t) {
			continue
		}
		st, _ := r.States.Get(t.Backend)
		out = append(out, Entry{ID: name, Backend: t.Backend, Model: t.Model, Alias: true, Info: st.Models[t.Model]})
	}
	for _, b := range r.States.Names() {
		if !access.AllowsBackend(b) {
			continue
		}
		st, _ := r.States.Get(b)
		for _, m := range st.List {
			if access.AllowsModel(b, m.ID) {
				out = append(out, Entry{ID: b + "/" + m.ID, Backend: b, Model: m.ID, Info: m})
			}
		}
	}
	return out
}
