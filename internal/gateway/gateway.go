// Package gateway is aigw's API-neutral core: for every request it authenticates the client, resolves the model to a
// backend, checks the client may use it, chooses the path (straight through when the backend speaks the client's
// API, else through a translator), calls the backend with retries, relays the response, and records everything
// that happened. It knows APIs only through the interfaces in internal/api, and never imports a module.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/telemetry"
)

// Options are what the gateway needs.
type Options struct {
	Config   *config.Config
	Modules  *api.Registry
	Backends []*backend.Backend
	Registry *backend.Registry
	Auth     *auth.Authenticator
	Observer observe.All
	// Calls is told about each inference request's steps, for the web UI's live view; nil tracks nothing.
	Calls observe.Calls
	// StoreErr reports a configured store that's down; while it is, every request is refused before authentication,
	// as the client set in memory may lack something the store holds. nil without a store.
	StoreErr func() error
	// Clients is the set of clients in force, which admins can change at runtime; nil is the config file's.
	Clients   func() *config.ClientSet
	Telemetry *telemetry.Provider
	Clock     clock.Clock
	Log       *slog.Logger
}

// Gateway serves the API routes of every module.
type Gateway struct {
	o        Options
	cfg      *config.Config
	backends map[string]*backend.Backend
	router   *router.Router
	clients  func() *config.ClientSet
	obs      observe.All
	tracer   trace.Tracer
	prop     propagation.TextMapPropagator
	log      *slog.Logger
	clk      clock.Clock
	// capture is the global content capture mode, the config's or OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT's.
	capture config.CaptureMode
}

// New builds the gateway.
func New(o Options) *Gateway {
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Calls == nil {
		o.Calls = observe.NopCalls{}
	}
	g := &Gateway{
		o: o, cfg: o.Config, backends: map[string]*backend.Backend{}, clients: o.Clients,
		obs: o.Observer, log: logging.Or(o.Log), clk: o.Clock, capture: config.NoContent,
		router: &router.Router{States: o.Registry, Default: o.Config.Routing.DefaultBackend, Aliases: router.Targets(o.Config.Aliases)},
	}
	for _, b := range o.Backends {
		g.backends[b.Name] = b
	}
	if g.clients == nil {
		set := o.Config.FileClientSet()
		g.clients = func() *config.ClientSet { return set }
	}
	if o.Telemetry != nil {
		g.tracer, g.prop = o.Telemetry.Tracer, o.Telemetry.Propagator
		g.capture = o.Telemetry.Settings.CaptureContent
	} else {
		g.tracer = noop.NewTracerProvider().Tracer("")
		g.prop = propagation.NewCompositeTextMapPropagator()
	}
	return g
}

// APIs are the aigw_api label values of every inbound endpoint, for metrics that start their series at zero.
func APIs(modules *api.Registry) []string {
	var out []string
	for _, m := range modules.Modules() {
		for _, ep := range m.Inbound().Endpoints() {
			if !slices.Contains(out, ep.Name) {
				out = append(out, ep.Name)
			}
		}
	}
	return out
}

// InferenceAPIs are the aigw_api label values of the inference endpoints, and ModelAPIs those of every endpoint whose
// requests name a model: the inference endpoints and showing one model. Requests naming an alias reach only these.
func InferenceAPIs(modules *api.Registry) []string { return apisOf(modules, api.KindInference) }

// ModelAPIs: see InferenceAPIs.
func ModelAPIs(modules *api.Registry) []string {
	return apisOf(modules, api.KindInference, api.KindModel)
}

func apisOf(modules *api.Registry, kinds ...api.EndpointKind) []string {
	var out []string
	for _, m := range modules.Modules() {
		for _, ep := range m.Inbound().Endpoints() {
			if slices.Contains(kinds, ep.Kind) && !slices.Contains(out, ep.Name) {
				out = append(out, ep.Name)
			}
		}
	}
	return out
}

// Routes are the server routes of every module's endpoints.
func (g *Gateway) Routes() []server.Route {
	var out []server.Route
	for _, m := range g.o.Modules.Modules() {
		for _, ep := range m.Inbound().Endpoints() {
			out = append(out, server.Route{Method: ep.Method, Path: ep.Path, Handler: g.handler(m, ep)})
		}
	}
	return out
}

func (g *Gateway) handler(m api.Module, ep api.Endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rq := &request{g: g, w: w, r: r, mod: m, in: m.Inbound(), ep: ep, start: time.Now(), live: observe.NopCall{}}
		trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("aigw.api", ep.Name))
		if g.o.StoreErr != nil && g.o.StoreErr() != nil {
			rq.storeDown()
			return
		}
		if !rq.authenticate() {
			return
		}
		if ep.Kind == api.KindInference {
			traceID := ""
			if sc := trace.SpanFromContext(r.Context()).SpanContext(); sc.IsSampled() {
				traceID = sc.TraceID().String()
			}
			rq.live = g.o.Calls.CallStarted(observe.CallStart{
				Arrived: rq.start, API: ep.Name, Client: rq.client, ClientAddress: api.ClientAddress(r.Context()),
				UserAgent: r.UserAgent(), TraceID: traceID,
			})
		}
		switch ep.Kind {
		case api.KindInference:
			rq.inference()
		case api.KindModels:
			rq.listModels()
		case api.KindModel:
			rq.showModel()
		case api.KindUnsupported:
			rq.reject("unsupported_endpoint", api.Errorf(api.ErrNotFound, "unsupported_endpoint", ep.Explanation))
		}
	})
}

// request is one request's state, from authentication to the log line.
type request struct {
	g     *Gateway
	w     http.ResponseWriter
	r     *http.Request
	mod   api.Module
	in    api.Inbound
	ep    api.Endpoint
	start time.Time

	client string
	cs     config.ClientSettings
	// model is the model the request was routed to, as <backend>/<model>, or the name as sent when it didn't resolve.
	model   string
	backend string
	// alias is the alias the request named, or "".
	alias string
	// live is told about the request's steps, for the web UI's live view.
	live observe.Call
}

func (rq *request) ctx() context.Context { return rq.r.Context() }

// challenge is the WWW-Authenticate value on a 401.
func (rq *request) challenge() string {
	realm := rq.g.cfg.Auth.Realm
	return fmt.Sprintf(`Bearer realm="%s", Basic realm="%s"`, realm, realm)
}

// storeDown refuses a request while the store is down, in its API's shape, with Retry-After.
func (rq *request) storeDown() {
	rq.g.obs.StoreRefused("api")
	trace.SpanFromContext(rq.ctx()).SetAttributes(attribute.String("error.type", "store_unavailable"))
	rq.w.Header().Set("Retry-After", server.StoreRetryAfter(rq.g.cfg))
	rq.in.WriteError(rq.w, api.Errorf(api.ErrUnavailable, "store_unavailable", server.StoreRefusal), "")
	rq.logLine(http.StatusServiceUnavailable, "store_unavailable", nil)
}

// authenticate checks the request's credential, answering 401 when it fails.
func (rq *request) authenticate() bool {
	span := trace.SpanFromContext(rq.ctx())
	o := rq.g.o.Auth.Check(rq.ctx(), rq.in.Credential(rq.r))
	if o.Cache != "" {
		span.SetAttributes(attribute.String("aigw.auth.cache", o.Cache))
	}
	if o.Wait > 0 {
		span.SetAttributes(attribute.Float64("aigw.auth.wait", o.Wait.Seconds()))
	}
	span.SetAttributes(attribute.String("aigw.auth.result", o.Result))
	if o.Result == auth.ResultBusy {
		span.SetAttributes(attribute.String("error.type", "auth_busy"))
		rq.w.Header().Set("Retry-After", auth.RetryAfter)
		rq.in.WriteError(rq.w, api.Errorf(api.ErrUnavailable, "busy",
			"too many password checks are waiting; try again shortly, or use a bearer token"), "")
		rq.logLine(http.StatusServiceUnavailable, "auth_busy", nil)
		return false
	}
	if !o.OK() {
		msg := "invalid credentials"
		if o.Result == auth.ResultMissing {
			msg = "no credentials: send Authorization: Bearer <token> or Basic auth"
		}
		span.SetAttributes(attribute.String("error.type", "auth_"+o.Result))
		rq.in.WriteError(rq.w, api.Errorf(api.ErrUnauthenticated, "invalid_api_key", msg), rq.challenge())
		rq.logLine(http.StatusUnauthorized, "auth_"+o.Result, nil)
		return false
	}
	// The client's settings as they are now: a request keeps them to its end, whatever an admin changes meanwhile.
	set := rq.g.clients()
	cs, ok := set.Settings(o.Client)
	if !ok || set.Disabled[o.Client] {
		// Auth's table and the client set are put in force one after the other, so a request checked against the
		// table an admin's change just replaced can find its client deleted or disabled. It's refused as it would be
		// now, never served with settings its client no longer has.
		rq.g.obs.AuthSuperseded()
		span.SetAttributes(attribute.String("error.type", "auth_superseded"))
		rq.in.WriteError(rq.w, api.Errorf(api.ErrUnauthenticated, "invalid_api_key", "invalid credentials"), rq.challenge())
		rq.logLine(http.StatusUnauthorized, "auth_superseded", nil)
		return false
	}
	rq.client, rq.cs = o.Client, cs
	span.SetAttributes(attribute.String("aigw.client", o.Client))
	return true
}

// allowed returns the client's backend restriction, or nil for none.
func (rq *request) allowed() func(string) bool {
	if rq.cs.Backends == nil {
		return nil
	}
	return func(b string) bool { return slices.Contains(rq.cs.Backends, b) }
}

// reject refuses a request before it reaches a backend: counted by reason, the reason on the span and in the log,
// and the client told in its API's shape.
func (rq *request) reject(reason string, e *api.Error) {
	rq.g.obs.RequestRejected(rq.client, rq.ep.Name, reason, rq.alias)
	rq.live.Rejected(reason, e.Status)
	trace.SpanFromContext(rq.ctx()).SetAttributes(attribute.String("error.type", reason))
	rq.in.WriteError(rq.w, e, "")
	rq.logLine(e.Status, reason, nil)
}

// routeError is what a client hears for a model that doesn't route. An unknown backend, a refused one and an unknown
// model get the same answer, so a restricted client learns nothing about backends it can't use.
func routeError(reason, model string) *api.Error {
	switch reason {
	case router.ReasonBadModel:
		return api.Errorf(api.ErrBadRequest, "invalid_model", fmt.Sprintf("model %q has no backend prefix: name it <backend>/<model>", model))
	case router.ReasonBackendUnavailable:
		return api.Errorf(api.ErrUnavailable, "backend_unavailable", fmt.Sprintf("model %q: its backend's models haven't been discovered yet; try again shortly", model))
	default:
		return api.Errorf(api.ErrNotFound, "model_not_found", fmt.Sprintf("model %q not found", model))
	}
}

// resolved records what a model name resolved to: the real model on the SERVER span and in the log line, whatever
// name the client used, and the alias when it used one. A name that didn't resolve to a backend stays as sent.
func (rq *request) resolved(sent string, route router.Route) {
	rq.model = sent
	if id := route.ID(); id != "" {
		rq.model = id
	}
	span := trace.SpanFromContext(rq.ctx())
	span.SetAttributes(attribute.String("aigw.model", rq.model))
	if route.Alias == "" {
		return
	}
	rq.alias = route.Alias
	span.SetAttributes(attribute.String("aigw.alias.name", route.Alias))
	if rq.g.log.Enabled(rq.ctx(), logging.LevelTrace) {
		rq.g.log.Log(rq.ctx(), logging.LevelTrace, "alias resolved", "client", rq.client, "alias", route.Alias, "target", route.ID())
	}
}

// listModels lists the models the client may use: first the aliases, each exactly when a request naming it would
// route for this client, then every allowed backend's models.
func (rq *request) listModels() {
	allowed := rq.allowed()
	var list []api.ListedModel
	for _, a := range rq.g.cfg.Aliases {
		t := rq.g.router.Aliases[a.Name]
		if (allowed != nil && !allowed(t.Backend)) || !rq.g.router.Available(t) {
			continue
		}
		st, _ := rq.g.o.Registry.Get(t.Backend)
		list = append(list, rq.listedAs(a.Name, t.Backend, t.Model, st.Models[t.Model]))
	}
	for _, name := range rq.g.o.Registry.Names() {
		if allowed != nil && !allowed(name) {
			continue
		}
		st, _ := rq.g.o.Registry.Get(name)
		for _, m := range st.List {
			list = append(list, rq.listed(name, m))
		}
	}
	if list == nil {
		list = []api.ListedModel{}
	}
	rq.in.WriteModels(rq.w, list)
	rq.logLine(http.StatusOK, "ok", nil)
}

func (rq *request) listed(backendName string, m api.ModelInfo) api.ListedModel {
	return rq.listedAs(backendName+"/"+m.ID, backendName, m.ID, m)
}

// listedAs is a backend's model as a client sees it under id: its prefixed ID, or an alias. A forwarded target the
// backend doesn't list has an empty entry, which the module fills with the fields its clients expect. The entry
// carries the model's configured price when one applies and the client sees costs.
func (rq *request) listedAs(id, backendName, backendModel string, m api.ModelInfo) api.ListedModel {
	lm := api.ListedModel{ID: id, Backend: backendName, Info: m, HidePricing: !rq.cs.SeesCosts}
	if rq.g.cfg.Routing.RewriteOwnedBy {
		lm.OwnedBy = backendName
	}
	if be, ok := rq.g.backends[backendName]; ok && rq.g.cfg.Costs.Enabled && rq.cs.SeesCosts {
		if p, ok := be.Settings.PriceFor(backendModel); ok {
			v := p.Values()
			lm.Pricing = &api.Pricing{
				Input: v.Input, Output: v.Output, CacheRead: v.CacheRead, CacheWrite: v.CacheWrite,
				Reasoning: v.Reasoning, Request: v.Request, Currency: be.Settings.Currency,
			}
		}
	}
	return lm
}

// showModel shows one model the client may use.
func (rq *request) showModel() {
	id := rq.r.PathValue("id")
	route, reason := rq.g.router.Resolve(id, rq.allowed())
	rq.resolved(id, route)
	// A forwarded name the backend doesn't list is unknown here, unless an alias names it: that's a configured name.
	if reason == "" && route.Forwarded && route.Alias == "" {
		reason = router.ReasonUnknownModel
	}
	if reason != "" {
		rq.reject(reason, routeError(reason, id))
		return
	}
	st, _ := rq.g.o.Registry.Get(route.Backend)
	rq.backend = route.Backend
	lm := rq.listedAs(route.ID(), route.Backend, route.Model, st.Models[route.Model])
	if route.Alias != "" {
		lm = rq.listedAs(route.Alias, route.Backend, route.Model, st.Models[route.Model])
	}
	rq.in.WriteModel(rq.w, lm)
	rq.logLine(http.StatusOK, "ok", nil)
}

// readBody reads the body up to the client's limit.
func (rq *request) readBody() ([]byte, bool, error) {
	limit := rq.cs.MaxRequestBody
	b, err := io.ReadAll(io.LimitReader(rq.r.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	// The body is in: lift the server's read deadline (server.request_body_timeout), so the connection's wait for the
	// client going away doesn't cut a long call.
	_ = http.NewResponseController(rq.w).SetReadDeadline(time.Time{})
	if int64(len(b)) > limit {
		return nil, true, nil
	}
	return b, false, nil
}

// writeDeadline gives the next write to the client server.write_timeout to complete: a client that stops reading is
// cut off, rather than pinning the call and its buffers.
func (rq *request) writeDeadline() {
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(rq.g.cfg.Server.WriteTimeout.D()))
}

// shuttingDown reports whether the request's context was cancelled because the shutdown grace ran out.
func shuttingDown(ctx context.Context) bool { return errors.Is(context.Cause(ctx), api.ErrShutdown) }

// logLine writes the request's line: one INFO line per request, unless logging.request_line is off.
func (rq *request) logLine(status int, outcome string, extra []any) {
	if !rq.g.cfg.Logging.RequestLine {
		return
	}
	attrs := []any{"client", rq.client, "api", rq.ep.Name, "backend", rq.backend, "model", rq.model}
	if rq.alias != "" {
		attrs = append(attrs, "alias", rq.alias)
	}
	attrs = append(attrs, "status", status, "outcome", outcome, "duration", time.Since(rq.start),
		"client_address", api.ClientAddress(rq.ctx()))
	rq.g.log.InfoContext(rq.ctx(), "request", append(attrs, extra...)...)
}
