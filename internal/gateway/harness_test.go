package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/api/openai"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/spend"
	"github.com/Scrin/aigw/internal/telemetry"
	"github.com/Scrin/aigw/internal/testutil"
)

// The tokens the harness's clients use.
const (
	tokenAgent      = "aigw_agent"
	tokenRestricted = "aigw_restricted"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// harness is aigw's request path in-process: the server's middleware, the gateway, real metrics, recorded spans, and
// fake backends.
type harness struct {
	t        *testing.T
	fakes    map[string]*testutil.Fake
	cfg      *config.Config
	metrics  *metrics.Metrics
	spans    *tracetest.SpanRecorder
	logs     *syncBuffer
	srv      *httptest.Server
	registry *backend.Registry
	disc     *backend.Discoverer
	backends []*backend.Backend
	events   *logRecorder
}

// logRecorder records the log records the gateway emits: its GenAI events.
type logRecorder struct {
	mu   sync.Mutex
	recs []sdklog.Record
}

func (r *logRecorder) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (r *logRecorder) OnEmit(_ context.Context, rec *sdklog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec.Clone())
	return nil
}
func (r *logRecorder) Shutdown(context.Context) error   { return nil }
func (r *logRecorder) ForceFlush(context.Context) error { return nil }

// named returns the recorded events with a name.
func (r *logRecorder) named(name string) []sdklog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []sdklog.Record
	for _, rec := range r.recs {
		if rec.EventName() == name {
			out = append(out, rec)
		}
	}
	return out
}

func recordAttr(rec sdklog.Record, key string) (attribute.Value, bool) {
	var v attribute.Value
	found := false
	rec.WalkAttributes(func(kv attribute.KeyValue) bool {
		if string(kv.Key) == key {
			v, found = kv.Value, true
			return false
		}
		return true
	})
	return v, found
}

type harnessOptions struct {
	// extra is YAML appended to the config.
	extra string
	// clients is YAML appended to the clients list.
	clients string
	// backendExtra is YAML added to every backend's block, and backendYAML to one backend's, by name.
	backendExtra string
	backendYAML  map[string]string
	// noDiscovery leaves backends unpolled.
	noDiscovery bool
	modules     []api.Module
	translators []api.Translator
	env         map[string]string
	capture     config.CaptureMode
	// logs turns log export on, recording the GenAI events.
	logs bool
	// storeErr is the store's state, as serve gives it.
	storeErr func() error
	// clientSet is the set of clients in force, as the client directory gives it; nil is the config file's.
	clientSet func(cfg *config.Config) *config.ClientSet
	// clock is the gateway's clock; nil is one that stands still.
	clock clock.Clock
	// spending counts what clients spend, in memory.
	spending bool
}

func newHarness(t *testing.T, o harnessOptions, fakes map[string]*testutil.Fake) *harness {
	t.Helper()
	var b strings.Builder
	b.WriteString(`
clients:
  - name: agent
    bearer_token_hashes: ["` + auth.HashToken(tokenAgent) + `"]
  - name: restricted
    bearer_token_hashes: ["` + auth.HashToken(tokenRestricted) + `"]
    backends: [alpha]
` + o.clients + `metrics: { auth: none }
retries: { initial_backoff: 1ms, max_backoff: 5ms }
logging: { level: trace }
backends:
`)
	for _, name := range sortedKeys(fakes) {
		b.WriteString("  - name: " + name + "\n    apis: { openai: { base_url: \"" + fakes[name].BaseURL() + "\" } }\n")
		if o.backendExtra != "" {
			b.WriteString(o.backendExtra)
		}
		b.WriteString(o.backendYAML[name])
	}
	b.WriteString(o.extra)
	cfg, err := config.Parse([]byte(b.String()))
	if err != nil {
		t.Fatalf("config: %v\n%s", err, b.String())
	}
	h := &harness{t: t, fakes: fakes, cfg: cfg, spans: tracetest.NewSpanRecorder(), logs: &syncBuffer{}}
	levels, _ := logging.ParseLevels(cfg.Logging.Level, cfg.Logging.Levels)
	root, _ := logging.New(logging.Options{Writer: h.logs, Levels: levels})
	modules := o.modules
	if modules == nil {
		modules = []api.Module{openai.New()}
	}
	reg := api.NewRegistry(modules, o.translators)
	h.metrics = metrics.New(cfg)
	env := config.Env{Getenv: func(k string) string { return o.env[k] }, ReadFile: func(string) ([]byte, error) { return nil, io.EOF }}
	secrets, err := backend.ResolveSecrets(cfg, env)
	if err != nil {
		t.Fatal(err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(h.spans), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	capture := o.capture
	if capture == "" {
		capture = config.NoContent
	}
	provider := &telemetry.Provider{
		Settings: &telemetry.Settings{CaptureContent: capture, LogsEnabled: o.logs}, Tracer: tp.Tracer("test"),
		Propagator: propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}),
		Events:     lognoop.NewLoggerProvider().Logger(""),
	}
	h.events = &logRecorder{}
	if o.logs {
		provider.Events = sdklog.NewLoggerProvider(sdklog.WithProcessor(h.events)).Logger("test")
	}
	for i := range cfg.Backends {
		be, err := backend.New(cfg, &cfg.Backends[i], secrets[cfg.Backends[i].Name], h.metrics)
		if err != nil {
			t.Fatal(err)
		}
		h.backends = append(h.backends, be)
	}
	h.registry = backend.NewRegistry(cfg)
	apiAuth, err := auth.ForAPI(cfg, h.metrics, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	if o.clock == nil {
		o.clock = clock.NewManual(time.Unix(1_000_000, 0))
	}
	h.metrics.Init(metrics.Bounds{APIs: APIs(reg), Backends: h.registry.Names(), Clients: map[string]config.Access{}})
	var clientSet func() *config.ClientSet
	if o.clientSet != nil {
		clientSet = func() *config.ClientSet { return o.clientSet(cfg) }
	}
	var spending Spending
	if o.spending {
		set := cfg.FileClientSet()
		l := spend.New(spend.Options{Config: cfg, Clients: func() *config.ClientSet { return set }, Clock: o.clock, Observer: h.metrics, Log: root.Component(logging.Gateway)})
		h.metrics.SpendingRatios(l.Ratios)
		spending = l
	}
	gw := New(Options{
		Config: cfg, Modules: reg, Backends: h.backends, Registry: h.registry, Auth: apiAuth, Observer: h.metrics,
		StoreErr: o.storeErr, Clients: clientSet, Spending: spending, Telemetry: provider, Clock: o.clock, Log: root.Component(logging.Gateway),
	})
	watch := router.NewAliasWatch(&router.Router{States: h.registry, Aliases: router.Targets(cfg.Aliases)}, cfg.Aliases, h.metrics, root.Component(logging.Discovery))
	watch.Start()
	h.disc = &backend.Discoverer{
		Backends: h.backends, Registry: h.registry, Modules: reg, Clock: clock.Real{}, Observer: h.metrics,
		Log: root.Component(logging.Discovery), Tracer: tp.Tracer("test"), OnPoll: watch.Polled,
	}
	if !o.noDiscovery {
		h.discover()
	}
	srv, err := server.New(server.Options{Config: cfg, Telemetry: provider, Observer: h.metrics, Routes: gw.Routes(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(srv.Handler())
	t.Cleanup(h.srv.Close)
	return h
}

func sortedKeys(m map[string]*testutil.Fake) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// discover polls every backend once.
func (h *harness) discover() {
	for _, b := range h.backends {
		h.disc.Poll(context.Background(), b)
	}
}

// do sends a request with a bearer token ("" for none) and extra headers.
func (h *harness) do(method, path, token, body string, headers map[string]string) *http.Response {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func (h *harness) post(path, token, body string) *http.Response { //nolint:unparam // M2's endpoints post elsewhere
	return h.do(http.MethodPost, path, token, body, nil)
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return m
}

// sseData returns the data of each event in a stream.
func sseData(s string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			out = append(out, d)
		}
	}
	return out
}

// metric reads a metric's value from the harness's registry, -1 when no series matches.
func (h *harness) metric(name string, labels map[string]string) float64 {
	return testutil.MetricValue(h.metrics.Registry(), name, labels)
}

// waitFor polls until cond holds, for what happens after a response is written.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// spanNamed returns the ended spans with a name.
func (h *harness) spansNamed(name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range h.spans.Ended() {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

func attr(s sdktrace.ReadOnlySpan, key string) any {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return a.Value.AsInterface()
		}
	}
	return nil
}

const chatBody = `{"model":"%s","messages":[{"role":"user","content":"Hi"}]%s}`
