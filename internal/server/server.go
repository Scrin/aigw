// Package server is aigw's HTTP side: the listeners, the route table under the base path, the middleware every
// request goes through (its SERVER span, trace headers, HTTP metrics and client address), the probes, /metrics with
// its own credential, and the graceful shutdown that counts the requests it had to cut.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/telemetry"
)

// Route is one API route a module serves.
type Route struct {
	Method, Path string
	Handler      http.Handler
}

// UIRoute is one route of the web UI, its path relative to where the UI is mounted.
type UIRoute struct {
	Method, Path string
	Handler      http.Handler
	// Files marks the UI's static files, which are never traced.
	Files bool
}

// UI is the web UI the server mounts: at ui.path under the base path on the API listener, or at ui.path on its own
// listener.
type UI struct {
	Routes []UIRoute
	// OnShutdown is called as shutdown begins, to end the UI's streams, which would otherwise hold the shutdown for its
	// whole grace.
	OnShutdown func()
}

// Options are what the server needs.
type Options struct {
	Config      *config.Config
	Telemetry   *telemetry.Provider
	Observer    observe.All
	Metrics     http.Handler
	MetricsAuth *auth.Authenticator
	// Ready reports whether aigw is ready, by the configured readiness rule.
	Ready func() bool
	// StoreErr reports a configured store that's down, nil while it's up or without a store. While it's down, every
	// route but the web UI's is refused, and both probes fail.
	StoreErr func() error
	Routes   []Route
	// UI is the web UI, or nil when it's off.
	UI  *UI
	Log *slog.Logger
}

// Addrs are the addresses the listeners are up on; Metrics and UI are "" when they share the API's.
type Addrs struct {
	API, Metrics, UI string
}

// Server is the running HTTP side.
type Server struct {
	o        Options
	cfg      *config.Config
	log      *slog.Logger
	trusted  []netip.Prefix
	api      *http.Server
	metrics  *http.Server
	ui       *http.Server
	cancel   context.CancelCauseFunc
	baseCtx  context.Context
	inflight atomic.Int64
	stopping atomic.Bool
	handlers sync.WaitGroup
	cors     *cors
	// preflights are the paths that have an OPTIONS route already.
	preflights map[string]bool
}

// Route names for metrics and spans that aren't API routes.
const unmatchedRoute = "unmatched"

// New builds the server and its routes.
func New(o Options) (*Server, error) {
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	s := &Server{o: o, cfg: o.Config, log: logging.Or(o.Log), preflights: map[string]bool{}}
	s.cors = newCORS(o.Config, o.Observer)
	for _, p := range o.Config.Server.TrustedProxies {
		pfx, err := netip.ParsePrefix(p)
		if err != nil {
			addr, err := netip.ParseAddr(p)
			if err != nil {
				return nil, fmt.Errorf("server.trusted_proxies: %q", p)
			}
			pfx = netip.PrefixFrom(addr, addr.BitLen())
		}
		s.trusted = append(s.trusted, pfx)
	}
	s.baseCtx, s.cancel = context.WithCancelCause(context.Background())

	base := o.Config.Server.BasePath
	apiMux := http.NewServeMux()
	traces := o.Config.Telemetry.Traces
	s.handle(apiMux, "GET", base+o.Config.Server.Paths.Healthz, http.HandlerFunc(s.healthz), traces.Probes, false)
	s.handle(apiMux, "GET", base+o.Config.Server.Paths.Readyz, http.HandlerFunc(s.readyz), traces.Probes, false)
	metricsHandler := s.metricsHandler()
	if o.Config.Metrics.Listen == "" {
		s.handle(apiMux, "GET", base+o.Config.Metrics.Path, metricsHandler, traces.MetricsScrapes, false)
	} else {
		mm := http.NewServeMux()
		s.handle(mm, "GET", o.Config.Metrics.Path, metricsHandler, traces.MetricsScrapes, false)
		s.handle(mm, "", "/", http.HandlerFunc(s.notFound), true, false)
		s.metrics = s.httpServer(o.Config.Metrics.Listen, mm)
	}
	for _, r := range o.Routes {
		s.handle(apiMux, r.Method, base+r.Path, r.Handler, true, true)
	}
	if o.UI != nil {
		ui := o.Config.UI
		if ui.Listen == "" {
			s.mountUI(apiMux, o.Config.UIMount())
			if ui.RootRedirect {
				s.handle(apiMux, http.MethodGet, base+"/{$}", s.rootRedirect(o.Config.UIMount()+"/", false), true, false)
			}
		} else {
			um := http.NewServeMux()
			s.mountUI(um, o.Config.UIMount())
			s.handle(um, http.MethodGet, "/{$}", s.rootRedirect(o.Config.UIMount()+"/", true), false, false)
			s.handle(um, "", "/", uiNotFound(o.Config.UIMount()), false, false)
			s.ui = s.httpServer(ui.Listen, um)
		}
	}
	s.handle(apiMux, "", "/", http.HandlerFunc(s.notFound), true, false)
	s.api = s.httpServer(o.Config.Server.Listen, apiMux)
	return s, nil
}

// mountUI registers the web UI's routes under mount. They get the middleware's metrics and client address, but no
// CORS (a page on another origin must not read the UI) and no place among the requests shutdown waits for and cuts.
// Spans only with telemetry.traces.ui, and never for the files.
func (s *Server) mountUI(mux *http.ServeMux, mount string) {
	traced := s.cfg.Telemetry.Traces.UI
	// The mount without its slash leads to the UI.
	s.handle(mux, http.MethodGet, mount, http.RedirectHandler(mount+"/", http.StatusMovedPermanently), false, false)
	for _, r := range s.o.UI.Routes {
		s.handle(mux, r.Method, mount+r.Path, r.Handler, traced && !r.Files, false)
	}
}

// rootRedirect answers the root: a browser loading a page is sent to the UI at target with a temporary redirect,
// anything else (API clients, scripts, probes) gets the 404 it always got. On the UI's own listener everyone is sent.
// The redirect leads to the web UI, so it stays while the store is down.
func (s *Server) rootRedirect(target string, always bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The answer depends on these headers, so no cache may hand one client's answer to another.
		w.Header().Set("Vary", "Accept, Sec-Fetch-Mode")
		w.Header().Set("Cache-Control", "no-store")
		if !always && !BrowserNavigation(r) {
			s.notFound(w, r)
			return
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	})
}

// BrowserNavigation reports whether a request is a browser loading a page: Sec-Fetch-Mode: navigate, which every
// current browser sends then, or, for a browser without Fetch Metadata, an Accept header that names text/html itself.
// curl's */* and an SDK's application/json don't.
func BrowserNavigation(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") {
		return true
	}
	for _, v := range r.Header.Values("Accept") {
		for part := range strings.SplitSeq(v, ",") {
			params := strings.Split(part, ";")
			if !strings.EqualFold(strings.TrimSpace(params[0]), "text/html") {
				continue
			}
			refused := false
			for _, p := range params[1:] {
				// q=0 says "not this type".
				if q, ok := strings.CutPrefix(strings.TrimSpace(p), "q="); ok && strings.Trim(q, "0.") == "" {
					refused = true
				}
			}
			if !refused {
				return true
			}
		}
	}
	return false
}

func uiNotFound(mount string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "404 page not found: this listener serves aigw's web UI under "+mount+"/\n")
	})
}

func (s *Server) httpServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: s.cfg.Server.ReadHeaderTimeout.D(),
		IdleTimeout:       s.cfg.Server.IdleTimeout.D(),
		BaseContext:       func(net.Listener) context.Context { return s.baseCtx },
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

func (s *Server) notFound(w http.ResponseWriter, _ *http.Request) {
	if s.storeErr() != nil {
		s.refuse(w, "other")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, "404 page not found: aigw serves the OpenAI-compatible API under /v1\n")
}

// storeErr is the store's state: nil while it's up, or without a store.
func (s *Server) storeErr() error {
	if s.o.StoreErr == nil {
		return nil
	}
	return s.o.StoreErr()
}

// StoreRefusal is what aigw answers while its store is down.
const StoreRefusal = "aigw's store is unavailable, so aigw refuses requests until it's back; try again shortly"

// StoreRetryAfter is the Retry-After for a request refused while the store is down, in seconds: the store is checked
// every store.ping_interval, so it may be back by then.
func StoreRetryAfter(cfg *config.Config) string {
	return strconv.FormatInt(max(1, int64(math.Ceil(cfg.Store.PingInterval.D().Seconds()))), 10)
}

// refuse answers a request with 503 while the store is down, and counts it under surface.
func (s *Server) refuse(w http.ResponseWriter, surface string) {
	s.o.Observer.StoreRefused(surface)
	w.Header().Set("Retry-After", StoreRetryAfter(s.cfg))
	http.Error(w, StoreRefusal, http.StatusServiceUnavailable)
}

// storeGate refuses every request while the store is down.
func (s *Server) storeGate(surface string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.storeErr() != nil {
			s.refuse(w, surface)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handle registers h on mux under the middleware. traced decides whether the request gets a SERVER span; counted
// decides whether it counts as an API request for the shutdown's cut count.
func (s *Server) handle(mux *http.ServeMux, method, path string, h http.Handler, traced, counted bool) {
	pattern := path
	if method != "" {
		pattern = method + " " + path
	}
	// The route label is the path as written, without the {$} that pins a pattern to its exact path.
	route := strings.TrimSuffix(path, "{$}")
	if path == "/" && method == "" {
		route = unmatchedRoute
	}
	mux.Handle(pattern, s.middleware(route, h, traced, counted))
	// Browsers ask an API route's path whether they may call it before they do; preflights aren't traced.
	if counted && !s.preflights[path] {
		s.preflights[path] = true
		mux.Handle(http.MethodOptions+" "+path, s.middleware(route, s.storeGate("api", http.HandlerFunc(s.cors.preflight)), false, false))
	}
}

// Run serves until ctx is done, then shuts down gracefully: it stops accepting, lets requests finish for the shutdown
// grace, then cancels what's left and counts it.
func (s *Server) Run(ctx context.Context, ready func(Addrs)) error {
	var lc net.ListenConfig
	apiLn, err := lc.Listen(ctx, "tcp", s.api.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", s.api.Addr, err)
	}
	var metricsLn, uiLn net.Listener
	if s.metrics != nil {
		if metricsLn, err = lc.Listen(ctx, "tcp", s.metrics.Addr); err != nil {
			_ = apiLn.Close()
			return fmt.Errorf("listening on %s for /metrics: %w", s.metrics.Addr, err)
		}
	}
	if s.ui != nil {
		if uiLn, err = lc.Listen(ctx, "tcp", s.ui.Addr); err != nil {
			_ = apiLn.Close()
			if metricsLn != nil {
				_ = metricsLn.Close()
			}
			return fmt.Errorf("listening on %s for the web UI: %w", s.ui.Addr, err)
		}
	}
	errs := make(chan error, 3)
	go func() { errs <- serve(s.api, apiLn) }()
	addrs := Addrs{API: apiLn.Addr().String()}
	if metricsLn != nil {
		addrs.Metrics = metricsLn.Addr().String()
		go func() { errs <- serve(s.metrics, metricsLn) }()
	}
	if uiLn != nil {
		addrs.UI = uiLn.Addr().String()
		go func() { errs <- serve(s.ui, uiLn) }()
	}
	s.log.Log(ctx, logging.LevelNotice, "listening", "address", addrs.API, "metrics_address", addrs.Metrics, "ui_address", addrs.UI)
	if ready != nil {
		ready(addrs)
	}
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	return s.shutdown()
}

func serve(srv *http.Server, ln net.Listener) error {
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) shutdown() error {
	s.stopping.Store(true)
	s.o.Observer.ShuttingDown(true)
	s.o.Observer.Ready(false)
	grace := s.cfg.Server.ShutdownGrace.D()
	s.log.Log(context.Background(), logging.LevelNotice, "shutting down", "grace", grace, "inflight", s.inflight.Load())
	if s.o.UI != nil && s.o.UI.OnShutdown != nil {
		// The UI's streams never end by themselves; ended now, they don't hold the drain for its whole grace.
		s.o.UI.OnShutdown()
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var err error
	if s.metrics != nil {
		// /metrics stays up until the API has drained, so the drain itself can be scraped.
		defer func() { _ = s.metrics.Close() }()
	}
	if s.ui != nil {
		defer func() {
			_ = s.ui.Shutdown(ctx)
			_ = s.ui.Close()
		}()
	}
	if err = s.api.Shutdown(ctx); err != nil {
		cut := s.inflight.Load()
		s.o.Observer.ShutdownCut(int(cut))
		s.log.Warn("shutdown grace ran out", "cut_requests", cut)
		s.cancel(api.ErrShutdown)
		done := make(chan struct{})
		go func() { s.handlers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		err = s.api.Close()
	}
	s.cancel(api.ErrShutdown)
	return err
}

// healthz answers 200 while aigw works, and 503 while its store is down, so an orchestrator restarts it. The body
// says no more: the probe is unauthenticated.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.storeErr() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "unhealthy\n")
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	ready := !s.stopping.Load() && s.storeErr() == nil && (s.o.Ready == nil || s.o.Ready())
	s.o.Observer.Ready(ready)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !ready {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not ready\n")
		return
	}
	_, _ = io.WriteString(w, "ready\n")
}

func (s *Server) metricsHandler() http.Handler {
	h := s.o.Metrics
	if h == nil {
		h = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// While the store is down, the scrape fails, so the target's up drops to 0 and generic alerts fire.
		if s.storeErr() != nil {
			s.refuse(w, "metrics")
			return
		}
		if s.o.MetricsAuth != nil {
			o := s.o.MetricsAuth.Check(r.Context(), auth.FromAuthorization(r.Header.Get("Authorization")))
			if o.Result == auth.ResultBusy {
				w.Header().Set("Retry-After", auth.RetryAfter)
				http.Error(w, "too many password checks are waiting; try again shortly", http.StatusServiceUnavailable)
				return
			}
			if !o.OK() {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+s.cfg.Auth.Realm+`", Basic realm="`+s.cfg.Auth.Realm+`"`)
				http.Error(w, "unauthorised: /metrics needs its own credential", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// clientAddress is the request's client: the socket's address, or the nearest untrusted address in X-Forwarded-For
// when the connection comes from a trusted proxy.
func (s *Server) clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !s.isTrusted(addr) {
		return host
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		a, err := netip.ParseAddr(hop)
		if err != nil {
			return host
		}
		if !s.isTrusted(a) {
			return a.String()
		}
		host = a.String()
	}
	return host
}

type schemeKey struct{}

// Scheme is the scheme the client reached aigw by: https when the connection is TLS, or when a trusted proxy says so
// in X-Forwarded-Proto; http otherwise.
func Scheme(ctx context.Context) string {
	if v, ok := ctx.Value(schemeKey{}).(string); ok {
		return v
	}
	return "http"
}

func (s *Server) scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !s.isTrusted(addr) {
		return "http"
	}
	// The first value is the one the outermost proxy, the one the client reached, wrote.
	first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	if strings.EqualFold(strings.TrimSpace(first), "https") {
		return "https"
	}
	return "http"
}

func (s *Server) isTrusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range s.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Methods are the HTTP methods a request is recorded under; any other is Other. net/http accepts any token as a
// method, so taking it as it came would let anyone, before authentication, grow the metrics without bound.
var Methods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
	http.MethodConnect, http.MethodOptions, http.MethodTrace,
}

// Other is the method of a request whose method isn't one of Methods, as the HTTP conventions name it.
const Other = "_OTHER"

// Method is the method a request is recorded under: its own when it's a known one, else Other.
func Method(m string) string {
	if slices.Contains(Methods, m) {
		return m
	}
	return Other
}

func (s *Server) middleware(route string, h http.Handler, traced, counted bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		s.o.Observer.HTTPActive(route, 1)
		if counted {
			s.handlers.Add(1)
			s.inflight.Add(1)
			defer func() {
				s.inflight.Add(-1)
				s.handlers.Done()
			}()
		}
		// The body, read or discarded, must arrive within the timeout, before authentication as after: a request that
		// announces a body and never sends it would otherwise hold its connection for good. The gateway lifts the
		// deadline once it has read the body, so a long stream isn't cut.
		// A write deadline the gateway set for an earlier request on this keep-alive connection is cleared: net/http
		// only resets one itself when its own WriteTimeout is set.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(s.cfg.Server.RequestBodyTimeout.D()))
		_ = rc.SetWriteDeadline(time.Time{})
		if counted {
			// CORS is for the API: never on /metrics or the probes, which a page must not read.
			s.cors.request(w, r)
		}
		clientAddr := s.clientAddress(r)
		ctx := api.WithClientAddress(r.Context(), clientAddr)
		ctx = context.WithValue(ctx, schemeKey{}, s.scheme(r))
		rw := &responseWriter{ResponseWriter: w}
		body := &countingBody{ReadCloser: r.Body}
		r.Body = body

		var span trace.Span
		method := Method(r.Method)
		if traced && s.o.Telemetry != nil {
			ctx = s.o.Telemetry.Propagator.Extract(ctx, propagation.HeaderCarrier(r.Header))
			name := method + " " + route
			ctx, span = s.o.Telemetry.Tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(
					attribute.String("http.request.method", method),
					attribute.String("http.route", route),
					attribute.String("url.path", r.URL.Path),
					attribute.String("client.address", clientAddr),
					attribute.String("user_agent.original", r.UserAgent()),
				))
			tr, id := telemetry.TraceHeaders(span.SpanContext())
			if tr != "" {
				if s.cfg.Server.TraceHeaders.TraceResponse {
					w.Header().Set("Traceresponse", tr)
				}
				if s.cfg.Server.TraceHeaders.XTraceID {
					w.Header().Set("X-Trace-Id", id)
				}
			}
		}
		h.ServeHTTP(rw, r.WithContext(ctx))
		status := rw.status
		if status == 0 {
			status = http.StatusOK
		}
		if span != nil {
			span.SetAttributes(attribute.Int("http.response.status_code", status))
			if status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
			span.End()
		}
		s.o.Observer.HTTPActive(route, -1)
		s.o.Observer.HTTPRequest(method, route, status, time.Since(start), body.n, rw.n)
	})
}

// responseWriter records the status and the bytes written. It passes flushes through for streams.
type responseWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (w *responseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.n += int64(n)
	return n, err
}

func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Status returns the status written so far, or 0.
func (w *responseWriter) Status() int { return w.status }

type countingBody struct {
	io.ReadCloser
	n int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	return n, err
}

// Handler is the API listener's handler, middleware and all, for tests that serve it themselves.
func (s *Server) Handler() http.Handler { return s.api.Handler }
