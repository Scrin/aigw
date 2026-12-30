package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/api/openai"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clients"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/gateway"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/spend"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlite"
	"github.com/Scrin/aigw/internal/telemetry"
	"github.com/Scrin/aigw/internal/version"
	"github.com/Scrin/aigw/internal/webapi"
	"github.com/Scrin/aigw/internal/webui"
)

func serve(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "the config file (default $AIGW_CONFIG, else "+config.DefaultPath+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runServer(ctx, config.ResolvePath(*path, os.Getenv), config.OSEnv(), os.Stdout, hooks{})
}

// hooks let tests watch and extend a server run.
type hooks struct {
	// listening is told the listeners' addresses once they're up.
	listening func(server.Addrs)
	// metrics is given the metrics once they exist, to read after the run.
	metrics func(*metrics.Metrics)
	// modules are API modules wired in besides the shipped ones.
	modules []api.Module
	// uiFiles stand in for the embedded web UI, so tests can serve one without -tags embed.
	uiFiles fs.FS
	// hub is given the web UI's live view once it exists.
	hub func(*live.Hub)
	// drivers stand in for the store drivers this build has.
	drivers []store.Driver
}

// drivers are the store drivers this build has: the only place they're wired in.
func drivers() []store.Driver { return []store.Driver{sqlite.Driver{}} }

// runServer is serve's body, with the environment and output as parameters for tests.
func runServer(ctx context.Context, file string, env config.Env, out io.Writer, h hooks) error {
	cfg, raw, err := loadConfig(file)
	if err != nil {
		return err
	}
	levels, err := logging.ParseLevels(cfg.Logging.Level, cfg.Logging.Levels)
	if err != nil {
		return err
	}
	root, err := logging.New(logging.Options{Writer: out, Format: cfg.Logging.Format, Levels: levels})
	if err != nil {
		return err
	}
	log := root.Component(logging.Main)

	tel, err := telemetry.Resolve(cfg, env)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	secrets, err := resolveSecrets(cfg, env)
	if err != nil {
		return err
	}
	withCredentials := 0
	for _, s := range secrets {
		if s.Authorization != "" {
			withCredentials++
		}
	}

	// The API modules: the only place they're wired in.
	modules := api.NewRegistry(append([]api.Module{openai.New()}, h.modules...), nil)

	m := metrics.New(cfg)
	if h.metrics != nil {
		h.metrics(m)
	}
	root.CountLines(m.LogLine)
	m.Init(bounds(cfg, modules))

	// Everything the core reports goes to the metrics and, with the web UI, to its live view too.
	clk := clock.Real{}
	registry := backend.NewRegistry(cfg)
	relaxed := relaxations(cfg, tel, levels)
	var obs observe.All = m
	var calls observe.Calls = observe.NopCalls{}
	var hub *live.Hub
	if cfg.UI.Enabled {
		hub = live.New(live.Options{
			Config: cfg, Registry: registry, Clock: clk, Observer: m, Version: version.String(), GoVersion: runtime.Version(),
			Relaxations: relaxationViews(relaxed), Log: root.Component(logging.UI),
		})
		obs, calls = observe.Tee{A: m, B: hub}, hub
		if h.hub != nil {
			h.hub(hub)
		}
	}

	provider, err := telemetry.Setup(ctx, tel, obs, root.Component(logging.Telemetry))
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := provider.Shutdown(sctx); err != nil {
			log.Warn("telemetry shutdown", "err", err)
		}
	}()
	if provider.AppLogs != nil {
		root.AlsoTo(provider.AppLogs)
	}

	// The store, when there is one: aigw runs only while it works, so it's opened before anything listens, and a store
	// that can't be opened stops aigw here.
	var storeErr func() error
	ready := func() bool {
		return (storeErr == nil || storeErr() == nil) && registry.Ready(cfg.Server.Readiness)
	}
	var st *store.Handle
	storeLog := root.Component(logging.Store)
	if cfg.Store.Driver != "" {
		ds := h.drivers
		if ds == nil {
			ds = drivers()
		}
		var tracer trace.Tracer
		if tel.TracesEnabled {
			tracer = provider.Tracer
		}
		st, err = store.Open(ctx, store.OpenOptions{
			Config: cfg, Drivers: ds, Observer: obs, Clock: clk, Log: root.Component(logging.Store), Tracer: tracer,
			TraceBackground: cfg.Telemetry.Traces.Store, Version: version.String(),
			OnChange: func(bool) { obs.Ready(ready()) },
		})
		if err != nil {
			storeLog.Log(ctx, logging.LevelCritical, "store unavailable", "err", err)
			return err
		}
		storeErr = st.Health().Err
		healthCtx, stopHealth := context.WithCancel(context.Background())
		healthDone := make(chan struct{})
		go func() { st.Health().Run(healthCtx); close(healthDone) }()
		// Last of all: after the server has stopped and everything that writes to the store has.
		defer func() {
			stopHealth()
			<-healthDone
			if err := st.Close(); err != nil {
				storeLog.Warn("closing the store", "err", err)
			}
		}()
		// The kept live view comes back before anything listens.
		if hub != nil && cfg.Store.Live.Enabled {
			hub.SetStore(st.Live())
			if err := startupRead(ctx, st, storeLog, "restoring the kept live view", hub.Restore(ctx)); err != nil {
				return err
			}
		}
		// Sessions are kept only while they're wanted: turning store.sessions off ends the ones kept.
		if !cfg.Store.Sessions.Enabled {
			if err := startupRead(ctx, st, storeLog, "clearing the kept sessions", st.Sessions().Clear(ctx)); err != nil {
				return err
			}
		}
	}

	apiAuth, err := auth.ForAPI(cfg, obs, clk)
	if err != nil {
		return err
	}
	// The clients in force: the config file's and, with store.clients, those made in the web UI. Every change is
	// published to auth, the metrics and the live view; the gateway reads the set itself.
	var storeClients store.Clients
	if st != nil {
		storeClients = st.Clients()
	}
	dir, err := clients.New(ctx, clients.Options{
		Config: cfg, Store: storeClients, Editable: cfg.Store.Clients.Enabled, Clock: clk, Log: root.Component(logging.UI),
		Observer: obs, HashPassword: apiAuth.HashPassword,
		OnChange: func(set *config.ClientSet, entries []clients.Entry, changed []string) {
			ids := make([]auth.Identity, 0, len(set.Clients))
			for _, c := range set.Clients {
				ids = append(ids, auth.Identity{Name: c.Name, TokenHashes: c.BearerTokenHashes, Basic: c.Basic, Disabled: set.Disabled[c.Name]})
			}
			// The directory refuses, or holds back, a client whose credentials auth can't read, so this fails only on a
			// bug: the client named is left out (its credentials refused), and every other change takes effect anyway.
			if err := apiAuth.SetIdentities(ids); err != nil {
				log.Error("a client's credentials can't be put in force", "err", err)
			}
			apiAuth.DropCached(changed...)
			m.ClientsChanged(set)
			if hub != nil {
				hub.SetClients(clientViews(entries))
			}
		},
	})
	if err != nil {
		// Unlike the live view or the sessions, aigw never starts without them: they may disable or revoke something.
		if st != nil {
			if herr := storeUnavailable(ctx, st, storeLog); herr != nil {
				return herr
			}
		}
		storeLog.Log(ctx, logging.LevelCritical, "the store's clients can't be read", "err", err)
		return fmt.Errorf("store: reading the clients made in the web UI: %w", err)
	}
	// What clients spend, for their spending limits: loaded before anything listens, or a restart would lift them.
	ledger, err := spendingLedger(ctx, cfg, st, dir.Set, clk, obs, root.Component(logging.Gateway), storeLog)
	if err != nil {
		return err
	}
	var spending gateway.Spending
	if ledger != nil {
		spending = ledger
		m.SpendingRatios(ledger.Ratios)
		if hub != nil {
			hub.SetSpending(ledger.Uses)
		}
	}
	if st != nil {
		// When the store comes back, aigw reloads its clients before it serves again: never from a set older than the
		// store's. What clients spent goes the other way: memory has it all, and the store gets it again.
		st.Health().BeforeUp(func(ctx context.Context) error {
			if ledger != nil {
				ledger.Resave()
			}
			return dir.Reload(ctx)
		})
	}
	metricsAuth, err := auth.ForMetrics(cfg, obs, clk)
	if err != nil {
		return err
	}
	backends := make([]*backend.Backend, 0, len(cfg.Backends))
	for i := range cfg.Backends {
		b, err := backend.New(cfg, &cfg.Backends[i], secrets[cfg.Backends[i].Name], obs)
		if err != nil {
			return err
		}
		backends = append(backends, b)
	}
	defer func() {
		for _, b := range backends {
			b.CloseIdle()
		}
	}()
	obs.Ready(ready())
	gw := gateway.New(gateway.Options{
		Config: cfg, Modules: modules, Backends: backends, Registry: registry, Auth: apiAuth, Observer: obs, Calls: calls,
		StoreErr: storeErr, Clients: dir.Set, Spending: spending, Telemetry: provider, Clock: clk,
		Log: root.Component(logging.Gateway),
	})
	// One router over the registry for the alias watch and the web UI's preview; the gateway builds its own the same way.
	rt := router.New(registry, cfg)
	aliases := router.NewAliasWatch(rt, cfg.Aliases, obs, root.Component(logging.Discovery))
	aliases.Start()
	disc := &backend.Discoverer{
		Backends: backends, Registry: registry, Modules: modules, Clock: clk, Observer: obs,
		Propagator: provider.Propagator, Log: root.Component(logging.Discovery), OnChange: func() { obs.Ready(ready()) },
		OnPoll: aliases.Polled,
	}
	if tel.TracesEnabled && cfg.Telemetry.Traces.Discovery {
		disc.Tracer = provider.Tracer
	}

	prices, currencies := priceSummary(cfg)
	m.ConfigLoaded(cfg, relaxed, time.Now())
	log.Log(ctx, logging.LevelNotice, "starting", "version", version.String(), "config", file,
		"clients", len(cfg.Clients), "backends", len(cfg.Backends), "aliases", len(cfg.Aliases), "store", cfg.Store.Driver,
		"backends_with_credentials", withCredentials, "costs", cfg.Costs.Enabled, "prices", prices, "currencies", currencies,
		"traces", tel.TracesEnabled, "logs_export", tel.LogsEnabled)
	warnRelaxations(ctx, log, relaxed)
	if ledger != nil && !cfg.KeepsSpending() {
		log.Info("spending limits are counted in memory: a restart resets them")
	}
	if tel.CaptureContentInvalid != "" {
		log.Warn("OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT isn't a capture mode; content capture stays off",
			"value", tel.CaptureContentInvalid)
	}

	var ui *server.UI
	if cfg.UI.Enabled {
		settings, err := effectiveSettings(cfg, raw, tel)
		if err != nil {
			return err
		}
		web, err := webUI(cfg, settings, h.uiFiles, hub, obs, clk, root.Component(logging.UI), dir, storeErr, rt)
		if err != nil {
			return err
		}
		if st != nil && cfg.Store.Sessions.Enabled {
			if err := startupRead(ctx, st, storeLog, "restoring the kept sessions", web.RestoreSessions(ctx, st.Sessions())); err != nil {
				return err
			}
			// Kept at a clean shutdown, after the server has stopped: a deferred call runs before the store closes.
			defer web.SaveSessions(context.Background(), st.Sessions())
		}
		ui = &server.UI{Routes: web.Routes(), OnShutdown: web.Shutdown}
		uiCtx, stopUI := context.WithCancel(ctx)
		defer stopUI()
		go web.Run(uiCtx)
		go hub.Run(uiCtx)
		how := "users"
		if cfg.UI.Auth.None {
			how = "none"
		}
		log.Log(ctx, logging.LevelNotice, "web ui", "path", cfg.UIMount()+"/", "listen", cfg.UI.Listen, "auth", how,
			"users", len(cfg.UI.Auth.Users))
	}

	srv, err := server.New(server.Options{
		Config: cfg, Telemetry: provider, Observer: obs, Metrics: m.Handler(), MetricsAuth: metricsAuth,
		Ready: ready, StoreErr: storeErr, Routes: gw.Routes(), UI: ui, Log: root.Component(logging.Server),
	})
	if err != nil {
		return err
	}
	discCtx, stopDiscovery := context.WithCancel(ctx)
	discDone := make(chan struct{})
	go func() { disc.Run(discCtx); close(discDone) }()
	persistCtx, stopPersist := context.WithCancel(context.Background())
	var persisting sync.WaitGroup
	if hub != nil {
		persisting.Go(func() { hub.Persist(persistCtx) })
	}
	if ledger != nil {
		persisting.Go(func() { ledger.Persist(persistCtx) })
	}
	err = srv.Run(ctx, h.listening)
	stopDiscovery()
	<-discDone
	// The last saves of the kept view and of what clients spent, once every request has ended.
	stopPersist()
	persisting.Wait()
	if hub != nil {
		hub.FinalSave(context.Background())
	}
	if ledger != nil {
		ledger.FinalSave(context.Background())
	}
	log.Log(context.Background(), logging.LevelNotice, "stopped")
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// spendingLedger makes the ledger of what clients spend, with what the store keeps of it (store.spending); nil when
// it's not kept and no client can have a limit. A ledger that can't be read stops aigw, as clients that can't be do:
// starting from zero would lift every limit. Turning store.spending off deletes what was kept.
func spendingLedger(ctx context.Context, cfg *config.Config, st *store.Handle, set func() *config.ClientSet, clk clock.Clock,
	obs observe.All, log, storeLog *slog.Logger,
) (*spend.Ledger, error) {
	if st != nil && !cfg.KeepsSpending() {
		if err := startupRead(ctx, st, storeLog, "clearing the kept client spending", st.Spending().Clear(ctx)); err != nil {
			return nil, err
		}
	}
	if !cfg.CountsSpending() {
		return nil, nil
	}
	o := spend.Options{Config: cfg, Clients: set, Clock: clk, Observer: obs, Log: log}
	if cfg.KeepsSpending() {
		o.Store = st.Spending()
	}
	l := spend.New(o)
	if err := l.Load(ctx); err != nil {
		if herr := storeUnavailable(ctx, st, storeLog); herr != nil {
			return nil, herr
		}
		storeLog.Log(ctx, logging.LevelCritical, "what clients spent can't be read", "err", err)
		return nil, fmt.Errorf("store: reading what clients spent, which their spending limits count from: %w", err)
	}
	return l, nil
}

// clientViews are the clients as the live view shows them.
func clientViews(entries []clients.Entry) []live.ClientView {
	out := make([]live.ClientView, 0, len(entries))
	for _, e := range entries {
		if e.Kept == nil {
			out = append(out, live.FileClientView(e.Client))
			continue
		}
		out = append(out, live.ClientView{
			Name: e.Name, Backends: e.Client.Backends, Models: live.ModelsOf(e.Client.Models), Limits: e.Client.Limits, CaptureContent: "inherit", Source: config.SourceStore,
			Enabled: e.Kept.Enabled, Description: e.Kept.Description, HeldBack: e.HeldBack,
		})
	}
	return out
}

// startupRead handles a startup step that reads or writes the store: a store that's down stops aigw, as one that
// can't be opened does; any other failure is logged, and aigw starts without what it couldn't read.
func startupRead(ctx context.Context, st *store.Handle, log *slog.Logger, what string, err error) error {
	if err == nil {
		return nil
	}
	if herr := storeUnavailable(ctx, st, log); herr != nil {
		return herr
	}
	log.Warn("a startup step on the store failed; starting without it", "step", what, "err", err)
	return nil
}

// storeUnavailable checks the store after a startup step on it failed: if the store itself is down, that's the
// failure, logged as CRITICAL, and aigw stops.
func storeUnavailable(ctx context.Context, st *store.Handle, log *slog.Logger) error {
	if herr := st.Health().Check(ctx); herr != nil {
		log.Log(ctx, logging.LevelCritical, "store unavailable", "err", herr)
		return fmt.Errorf("store: %w", herr)
	}
	return nil
}

// webUI builds the web UI's API over its files (the embedded build, or files a test gives) and the live view.
func webUI(cfg *config.Config, settings []config.Setting, files fs.FS, hub *live.Hub, obs observe.All, clk clock.Clock, log *slog.Logger,
	dir *clients.Directory, storeErr func() error, rt *router.Router,
) (*webapi.API, error) {
	if files == nil {
		files = webui.Files()
	}
	if files == nil {
		return nil, webapi.ErrNoUI
	}
	fh, err := webui.NewHandler(files, cfg.UIMount())
	if err != nil {
		return nil, err
	}
	uiAuth, err := auth.ForUI(cfg, obs, clk)
	if err != nil {
		return nil, err
	}
	s := cfg.UI.Auth.Session
	sessions := webapi.NewSessions(clk, obs, s.IdleTimeout.D(), s.MaxLifetime.D(), s.MaxSessions)
	return webapi.New(webapi.Options{
		Clients: dir, StoreErr: storeErr, Router: rt,
		Config: cfg, Auth: uiAuth, Sessions: sessions, Observer: obs, Clock: clk, Files: fh, Hub: hub, Settings: settings, Log: log,
	}), nil
}

func resolveSecrets(cfg *config.Config, env config.Env) (map[string]backend.Secrets, error) {
	s, err := backend.ResolveSecrets(cfg, env)
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	return s, nil
}

// bounds are the label values metrics create every series for at startup.
func bounds(cfg *config.Config, modules *api.Registry) metrics.Bounds {
	b := metrics.Bounds{
		Clients: map[string]config.Access{}, APIs: gateway.APIs(modules), InferenceAPIs: gateway.InferenceAPIs(modules),
		ModelAPIs: gateway.ModelAPIs(modules), Realms: []string{auth.RealmAPI, auth.RealmMetrics},
		Schemes: auth.Schemes, AuthResults: auth.Results, Components: logging.Components, UI: cfg.UI.Enabled,
		Store: cfg.Store.Driver != "", StoreClients: cfg.Store.Clients.Enabled,
	}
	if cfg.UI.Enabled {
		b.Realms = append(b.Realms, auth.RealmUI)
	}
	for _, a := range cfg.Aliases {
		backendName, model, _ := a.Split()
		b.Aliases = append(b.Aliases, metrics.AliasBound{Name: a.Name, Backend: backendName, Model: model})
	}
	for _, n := range logging.Names {
		l, _ := logging.ParseLevel(n)
		b.LogLevels = append(b.LogLevels, logging.Name(l))
	}
	for _, be := range cfg.Backends {
		b.Backends = append(b.Backends, be.Name)
	}
	b.PricedModels = pricedModels(cfg)
	for i := range cfg.Clients {
		s := cfg.ClientSettings(&cfg.Clients[i])
		b.Clients[cfg.Clients[i].Name] = s.Access()
		if s.Spending != nil {
			b.Limited = append(b.Limited, cfg.Clients[i].Name)
		}
	}
	return b
}

// pricedModels are, by backend, the models a price applies to that the config names, as the metrics label them: a static
// list's, aliases' targets, and the one label all forwarded names share, where a price may apply to one. Discovery
// reports the models it finds itself.
func pricedModels(cfg *config.Config) map[string][]string {
	out := map[string][]string{}
	for i := range cfg.Backends {
		s, name := cfg.Settings(&cfg.Backends[i]), cfg.Backends[i].Name
		add := func(model string) {
			if _, ok := s.PriceFor(model); ok {
				out[name] = append(out[name], model)
			}
		}
		if !s.DiscoveryEnabled {
			for _, m := range s.Models {
				add(m)
			}
		}
		for _, a := range cfg.Aliases {
			if backendName, model, _ := a.Split(); backendName == name {
				add(model)
			}
		}
		if s.ForwardUnknown && len(s.Prices) > 0 {
			out[name] = append(out[name], observe.OtherModel)
		}
	}
	return out
}

// priceSummary counts the price entries across backends and lists the currencies the backends' costs are in.
func priceSummary(cfg *config.Config) (int, []string) {
	n := 0
	var currencies []string
	for i := range cfg.Backends {
		s := cfg.Settings(&cfg.Backends[i])
		n += len(s.Prices)
		if !slices.Contains(currencies, s.Currency) {
			currencies = append(currencies, s.Currency)
		}
	}
	slices.Sort(currencies)
	return n, currencies
}

// relaxations are the security relaxations in force, by setting; insecure_skip_verify lists its backends.
func relaxations(cfg *config.Config, tel *telemetry.Settings, levels logging.Levels) map[string][]string {
	out := map[string][]string{}
	if cfg.Metrics.Auth.None {
		out["metrics_auth_none"] = nil
	}
	if cfg.AnonymousClient() != "" {
		out["anonymous_access"] = nil
	}
	for _, b := range cfg.Backends {
		if b.TLS != nil && b.TLS.InsecureSkipVerify {
			out["insecure_skip_verify"] = append(out["insecure_skip_verify"], b.Name)
		}
	}
	if (tel.TracesEnabled && tel.Traces.TLS.InsecureSkipVerify) || (tel.LogsEnabled && tel.Logs.TLS.InsecureSkipVerify) {
		out["otlp_insecure_skip_verify"] = nil
	}
	capture := tel.CaptureContent.Any()
	for _, b := range cfg.Backends {
		if m, err := config.ParseCaptureMode(b.CaptureContent); err == nil && m.Any() {
			capture = true
		}
	}
	for _, c := range cfg.Clients {
		if m, err := config.ParseCaptureMode(c.CaptureContent); err == nil && m.Any() {
			capture = true
		}
	}
	if capture {
		out["content_capture"] = nil
	}
	if levels.Lowest() <= logging.LevelTrace {
		out["trace_logging"] = nil
	}
	if cfg.UI.Enabled && cfg.UI.Auth.None {
		out["ui_auth_none"] = nil
	}
	if cfg.UI.Enabled && !cfg.UI.Auth.None && cfg.UI.Auth.Session.SecureCookie == config.SecureCookieNever {
		out["ui_insecure_cookie"] = nil
	}
	return out
}

// relaxationViews are the relaxations in force as the web UI shows them, in their fixed order.
func relaxationViews(relaxed map[string][]string) []live.Relaxation {
	out := []live.Relaxation{}
	for _, s := range observe.RelaxedSettings {
		if backends, ok := relaxed[s]; ok {
			out = append(out, live.Relaxation{Setting: s, What: relaxationMessages[s], Backends: backends})
		}
	}
	return out
}

// relaxationMessages say what each relaxation means.
var relaxationMessages = map[string]string{
	"metrics_auth_none":         "/metrics is open: metrics.auth is none",
	"anonymous_access":          "anonymous access is on: requests without credentials are served",
	"insecure_skip_verify":      "TLS verification is off for some backends",
	"otlp_insecure_skip_verify": "TLS verification is off for the OTLP endpoint: its headers and any captured content go to an unchecked server",
	"content_capture":           "content capture is on: prompts and responses go to the telemetry backends",
	"trace_logging":             "TRACE logging is on: request and response bodies go to the log",
	"ui_auth_none":              "the web UI is open: ui.auth is none, so anyone who reaches it sees every request and the settings",
	"ui_insecure_cookie":        "the web UI's session cookie is never Secure (ui.auth.session.secure_cookie: never), so it travels over plain HTTP too",
}

func warnRelaxations(ctx context.Context, log *slog.Logger, relaxed map[string][]string) {
	msgs := relaxationMessages
	for _, s := range observe.RelaxedSettings {
		backends, ok := relaxed[s]
		switch {
		case ok && len(backends) > 0:
			log.WarnContext(ctx, "security relaxation", "setting", s, "what", msgs[s], "backends", backends)
		case ok:
			log.WarnContext(ctx, "security relaxation", "setting", s, "what", msgs[s])
		}
	}
}
