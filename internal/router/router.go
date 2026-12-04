// Package router turns a model a client names into a route: the backend and the model as the backend knows it. It
// applies the client's backend restriction, so a refused backend can't be told apart from one that doesn't exist.
package router

import (
	"strings"

	"github.com/Scrin/aigw/internal/backend"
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

// Resolve routes a model for a client that may use the backends allowed lets through (nil allows every backend). The
// checks run in an order that keeps a refused backend from showing: unknown or not allowed first, then readiness,
// then the model.
func (r *Router) Resolve(model string, allowed func(string) bool) (Route, string) {
	b, m, ok := r.Split(model)
	if !ok {
		return Route{}, ReasonBadModel
	}
	st, exists := r.States.Get(b)
	if !exists {
		return Route{}, ReasonUnknownBackend
	}
	if allowed != nil && !allowed(b) {
		return Route{}, ReasonBackendNotAllowed
	}
	if !st.Ready {
		return Route{}, ReasonBackendUnavailable
	}
	if st.Has(m) {
		return Route{Backend: b, Model: m}, ""
	}
	if st.ForwardUnknown {
		return Route{Backend: b, Model: m, Forwarded: true}, ""
	}
	return Route{}, ReasonUnknownModel
}
