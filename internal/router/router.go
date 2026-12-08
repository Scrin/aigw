// Package router turns a model a client names into a route: the backend and the model as the backend knows it. It
// applies the client's backend restriction, so a refused backend can't be told apart from one that doesn't exist.
package router

import (
	"strings"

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
}

// Router resolves models.
type Router struct {
	States States
	// Default is the backend for model names without a prefix, or "".
	Default string
	// Aliases are the aliases' targets, by alias name.
	Aliases map[string]Target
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

// Resolve routes a model for a client that may use the backends allowed lets through (nil allows every backend). An
// alias is looked up first, then the name is split. The checks run in an order that keeps a refused backend from
// showing: unknown or not allowed first, then readiness, then the model. A refused route still names its backend and
// model once the name resolved to them, so the refusal is recorded against the real model.
//
// An alias whose target the client may not use is invisible to it: the name resolves as if there were no such alias,
// so the answer can't tell the client the alias exists.
func (r *Router) Resolve(model string, allowed func(string) bool) (Route, string) {
	var route Route
	if t, ok := r.Aliases[model]; ok && (allowed == nil || allowed(t.Backend)) {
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
	if allowed != nil && !allowed(route.Backend) {
		return route, ReasonBackendNotAllowed
	}
	if !st.Ready {
		return route, ReasonBackendUnavailable
	}
	if st.Has(route.Model) {
		return route, ""
	}
	if st.ForwardUnknown {
		route.Forwarded = true
		return route, ""
	}
	return route, ReasonUnknownModel
}

// Available reports whether a request for a target would route now, leaving any client's restriction aside: its
// backend is ready and lists the model, or forwards models it doesn't list.
func (r *Router) Available(t Target) bool {
	st, ok := r.States.Get(t.Backend)
	return ok && st.Ready && (st.Has(t.Model) || st.ForwardUnknown)
}
