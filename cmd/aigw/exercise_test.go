package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/sse"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlite"
	"github.com/Scrin/aigw/internal/store/storetest"
	"github.com/Scrin/aigw/internal/testutil"
)

// TestEveryMetricIsExercised runs aigw serve through a scenario suite and fails if a documented metric, or a value
// of a fixed label set, was never touched. It catches a metric that's documented but not wired, and an outcome that
// can't happen; a new metric or outcome needs a scenario here.
func TestEveryMetricIsExercised(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the whole scenario suite")
	}
	x := newExercise(t)
	defer x.close()

	x.reset()
	x.authentication()
	x.rejections()
	x.successes()
	x.content()
	x.attempts()
	x.discovery()
	x.aliases()
	x.costs()
	x.spending()
	x.sampling()
	x.cors()
	x.ui()
	x.admin()
	x.scrapes()
	x.kept()
	x.store()
	x.shutdown()

	x.check()
	x.consistent()
}

// exempt are metrics no scenario can touch, and why.
var exempt = map[string]string{
	"aigw_ui_restored_total": "needs a restart with a kept view: TestLiveViewKeptAcrossRestart covers it",
	"aigw_auth_superseded_total": "needs an admin's change to land between a request's credential check and its settings: " +
		"internal/gateway's TestClientGoneWhileChecked covers it",
}

type exercise struct {
	hub      *live.Hub
	faulty   *storetest.Faulty
	watcher  *uiStream
	t        *testing.T
	main     *testutil.Fake
	slow     *testutil.Fake
	flaky    *testutil.Fake
	priced   *testutil.Fake
	otlp     *httptest.Server
	m        *metrics.Metrics
	base     string
	stop     func() error
	logs     *syncBuffer
	cleanups []func()
}

// closedPort is a local address nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func newExercise(t *testing.T) *exercise {
	t.Helper()
	x := &exercise{
		t: t, main: testutil.NewTLSFake("m1", "e1"), slow: testutil.NewFake("m1"), flaky: testutil.NewFake("f1"), priced: testutil.NewFake("p1", "p2"),
		faulty: &storetest.Faulty{Driver: sqlite.Driver{}},
	}
	x.cleanups = append(x.cleanups, x.main.Close, x.slow.Close, x.flaky.Close, x.priced.Close)
	// The OTLP collector is slow and fails every other export, so exports fail and queues overflow.
	var n atomic.Int64
	x.otlp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(20 * time.Millisecond)
		if n.Add(1)%2 == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	x.cleanups = append(x.cleanups, x.otlp.Close)

	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, x.main.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	pwAlice, _ := auth.HashPassword("pw-alice")
	pwBob, _ := auth.HashPassword("pw-bob")
	mainURL := strings.Replace(x.main.BaseURL(), "127.0.0.1", "localhost", 1)
	cfg := fmt.Sprintf(`
server: { listen: "127.0.0.1:0", shutdown_grace: 300ms, cors: { allowed_origins: ["https://app.example.com"] } }
auth:
  cache: { ttl: 2s, max_entries: 1 }   # longer than a password check takes on a loaded machine
  password_check_concurrency: 1
  password_check_queue: 1
  anonymous: { client: guest }
clients:
  - { name: agent, bearer_token_hashes: [%q] }
  - { name: restricted, bearer_token_hashes: [%q], backends: [main] }
  - { name: alice, basic: { username: alice, password_hash: %q } }
  - { name: bob, basic: { username: bob, password_hash: %q } }
  - { name: loud, bearer_token_hashes: [%q], capture_content: SPAN_AND_EVENT }
  - { name: tiny, bearer_token_hashes: [%q], max_request_body: 64 }
  - { name: guest, backends: [main] }
  - { name: spender, bearer_token_hashes: [%q], limits: { spending: { daily: { EUR: 1 }, weekly: { EUR: 2 }, monthly: { EUR: 4 } } } }
metrics: { auth: { bearer_token_hashes: [%q] } }
retries: { max: 1, initial_backoff: 1ms, max_backoff: 5ms, on_status: [429, 500, 502, 503, 504] }
discovery: { interval: 40ms, timeout: 150ms }
telemetry:
  otlp: { endpoint: %q }
  traces:
    sampler: { type: parentbased_traceidratio, ratio: 1 }
    probes: true
    metrics_scrapes: true
    batch: { max_queue_size: 1, max_export_batch_size: 1, schedule_delay: 5ms, export_timeout: 1s }
  logs:
    enabled: true
    app_logs: true
    details_events: always
    batch: { max_queue_size: 1, max_export_batch_size: 1, schedule_delay: 5ms, export_timeout: 1s }
  capture_content_max_bytes: 200
logging: { level: debug }
backends:
  - name: main
    apis: { openai: { base_url: %q } }
    tls: { ca_file: %q, server_name: example.com }
  - name: slow
    apis: { openai: { base_url: %q } }
    timeouts: { request: 400ms, stream_idle: 100ms }
    retries: { max: 0 }
  - name: flaky
    apis: { openai: { base_url: %q } }
    max_response_body: 2KiB
  - name: down
    apis: { openai: { base_url: "http://%s/v1" } }
    discovery: { enabled: false, models: [m1] }
  - name: ghost
    apis: { openai: { base_url: "http://%s/v1" } }
  - name: priced
    apis: { openai: { base_url: %q } }
    costs: { currency: EUR, prices: [{ model: p1, input: 1, output: 2 }] }
aliases:
  - { name: chat, target: main/m1 }
  - { name: slowpoke, target: slow/m1 }
  - { name: vanishing, target: flaky/f1 }
ui:
  enabled: true
  auth:
    users:
      - { name: carol, basic: { username: carol, password_hash: %q }, bearer_token_hashes: [%q], role: admin }
      - { name: dave, bearer_token_hashes: [%q] }
    session: { idle_timeout: 300ms, max_lifetime: 600ms, max_sessions: 1 }
  stream: { ping: 20ms, max_streams: 2 }   # discovery polls every 40ms: the streams go quiet for less
  recent_requests: 5                      # few, so saves that keep failing drop some
store:
  driver: sqlite
  ping_interval: 100ms
  ping_timeout: 500ms                     # well past a loaded machine's slowest write, so no ping fails by accident
  sqlite: { path: %q }
  live: { enabled: true, flush_interval: 100ms }
  sessions: { enabled: true }
  clients: { enabled: true }
  spending: { flush_interval: 50ms }
`, auth.HashToken("aigw_agent"), auth.HashToken("aigw_restricted"), pwAlice, pwBob, auth.HashToken("aigw_loud"),
		auth.HashToken("aigw_tiny"), auth.HashToken("aigw_spender"), auth.HashToken("aigw_metrics"), x.otlp.URL, mainURL, ca, x.slow.BaseURL(), x.flaky.BaseURL(),
		closedPort(t), closedPort(t), x.priced.BaseURL(), pwAlice, auth.HashToken("aigw_ui_carol"), auth.HashToken("aigw_ui_dave"), filepath.Join(dir, "aigw.db"))
	file := filepath.Join(dir, "aigw.yaml")
	if err := os.WriteFile(file, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	x.logs = &syncBuffer{}
	addrs := make(chan string, 1)
	mch := make(chan *metrics.Metrics, 1)
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, file, config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}, x.logs, hooks{
			listening: func(a server.Addrs) { addrs <- a.API },
			metrics:   func(m *metrics.Metrics) { mch <- m },
			modules:   []api.Module{echoModule{}},
			uiFiles:   testUI,
			hub:       func(h *live.Hub) { x.hub = h },
			drivers:   []store.Driver{x.faulty},
		})
	}()
	x.m = <-mch
	select {
	case a := <-addrs:
		x.base = "http://" + a
	case err := <-done:
		t.Fatalf("server stopped: %v\n%s", err, x.logs)
	case <-time.After(10 * time.Second):
		t.Fatal("server didn't start")
	}
	x.stop = func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			return fmt.Errorf("server didn't stop")
		}
	}
	x.waitMetric("the backends to be discovered", "aigw_backend_ready", map[string]string{"aigw_backend": "flaky"})
	x.waitMetric("main", "aigw_backend_ready", map[string]string{"aigw_backend": "main"})
	x.waitMetric("slow", "aigw_backend_ready", map[string]string{"aigw_backend": "slow"})
	x.waitMetric("priced", "aigw_backend_ready", map[string]string{"aigw_backend": "priced"})
	// A page that watches the whole run, as a script with a UI user's token: it sees every kind of event, and the
	// shutdown ends it.
	x.watcher = x.openStream(map[string]string{"Authorization": bearer("aigw_ui_carol")}, nil)
	if x.watcher.status != 200 {
		t.Fatalf("the watching stream: %d", x.watcher.status)
	}
	return x
}

func (x *exercise) close() {
	for _, c := range x.cleanups {
		c()
	}
}

func (x *exercise) metric(name string, labels map[string]string) float64 {
	return testutil.MetricValue(x.m.Registry(), name, labels)
}

func (x *exercise) waitMetric(what, name string, labels map[string]string) {
	x.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for x.metric(name, labels) < 1 {
		if time.Now().After(deadline) {
			x.t.Fatalf("timed out waiting for %s (%s %v)\n%s", what, name, labels, x.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// do sends a request; authz is the whole Authorization value.
func (x *exercise) do(method, path, authz, body string, headers map[string]string) (int, string) {
	x.t.Helper()
	req, _ := http.NewRequest(method, x.base+path, strings.NewReader(body))
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (x *exercise) chat(authz, model, extra string) (int, string) {
	return x.do("POST", "/v1/chat/completions", authz, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]`+extra+`}`, nil)
}

func bearer(t string) string { return "Bearer " + t }

func basic(u, p string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p)) }

func (x *exercise) expect(what string, got, want int) {
	x.t.Helper()
	if got != want {
		x.t.Errorf("%s: status %d, want %d", what, got, want)
	}
}

func (x *exercise) authentication() {
	agent := bearer("aigw_agent")
	c, _ := x.chat(agent, "main/m1", "")
	x.expect("chat", c, 200)
	c, _ = x.do("GET", "/v1/models", "", "", nil)
	x.expect("anonymous", c, 200)
	c, _ = x.do("GET", "/v1/models", "Bearer", "", nil)
	x.expect("malformed", c, 401)
	c, _ = x.do("GET", "/v1/models", "Digest x", "", nil)
	x.expect("unsupported", c, 401)
	c, _ = x.do("GET", "/v1/models", bearer("aigw_wrong"), "", nil)
	x.expect("unknown", c, 401)
	c, _ = x.do("GET", "/v1/models", basic("alice", "pw-alice"), "", nil)
	x.expect("alice", c, 200)
	c, _ = x.do("GET", "/v1/models", basic("alice", "pw-alice"), "", nil)
	x.expect("alice cached", c, 200)
	c, _ = x.do("GET", "/v1/models", basic("bob", "pw-bob"), "", nil) // pushes alice out: the cache holds one
	x.expect("bob", c, 200)
	c, _ = x.do("GET", "/v1/models", basic("alice", "wrong"), "", nil)
	x.expect("wrong password", c, 401)
	time.Sleep(2100 * time.Millisecond)
	c, _ = x.do("GET", "/v1/models", basic("bob", "pw-bob"), "", nil) // bob's entry has expired
	x.expect("bob again", c, 200)
	// A burst of password checks: one runs, one waits, the rest are turned away as busy.
	codes := make(chan int, 8)
	for range 8 {
		go func() { c, _ := x.do("GET", "/v1/models", basic("alice", "nope"), "", nil); codes <- c }()
	}
	busy := 0
	for range 8 {
		if <-codes == http.StatusServiceUnavailable {
			busy++
		}
	}
	if busy == 0 {
		x.t.Error("a burst of password checks past the queue turned none away")
	}
}

func (x *exercise) rejections() {
	agent := bearer("aigw_agent")
	for _, r := range []struct {
		what, authz, path, body string
		status                  int
	}{
		{"bad_request", agent, "/v1/chat/completions", "not json", 400},
		{"body_too_large", bearer("aigw_tiny"), "/v1/chat/completions", `{"model":"main/m1","pad":"` + strings.Repeat("x", 100) + `"}`, 413},
		{"bad_model", agent, "/v1/chat/completions", `{"model":"m1"}`, 400},
		{"unknown_backend", agent, "/v1/chat/completions", `{"model":"zeta/m1"}`, 404},
		{"backend_not_allowed", bearer("aigw_restricted"), "/v1/chat/completions", `{"model":"slow/m1"}`, 404},
		{"backend_unavailable", agent, "/v1/chat/completions", `{"model":"ghost/m1"}`, 503},
		{"unknown_model", agent, "/v1/chat/completions", `{"model":"main/nope"}`, 404},
	} {
		c, _ := x.do("POST", r.path, r.authz, r.body, nil)
		x.expect(r.what, c, r.status)
	}
	c, _ := x.do("POST", "/v1/chat/completions", agent, `{"model":"main/m1"}`, map[string]string{"Content-Type": "text/plain"})
	x.expect("unsupported_media_type", c, 415)
	c, _ = x.do("BREW", "/v1/models", "", "", nil) // an invented method, recorded as _OTHER
	x.expect("an unknown method", c, 404)
	c, _ = x.do("GET", "/v1/responses/resp_1", agent, "", nil)
	x.expect("unsupported_endpoint", c, 404)
	c, _ = x.do("POST", "/echo/v1/say", "", `{"model":"main/m1"}`, map[string]string{"X-Echo-Key": "aigw_agent"})
	x.expect("no_translator", c, 400)
}

func (x *exercise) successes() {
	agent := bearer("aigw_agent")
	c, _ := x.chat(agent, "main/m1", `,"stream":true`)
	x.expect("stream", c, 200)
	x.main.Script(testutil.Step{NoUsage: true})
	c, _ = x.chat(agent, "main/m1", `,"stream":true`)
	x.expect("stream without usage", c, 200)
	c, _ = x.do("POST", "/v1/responses", agent, `{"model":"main/m1","input":"hi"}`, nil)
	x.expect("responses", c, 200)
	c, _ = x.do("POST", "/v1/embeddings", agent, `{"model":"main/e1","input":"hi"}`, nil)
	x.expect("embeddings", c, 200)
	c, _ = x.do("GET", "/v1/models/main/m1", agent, "", nil)
	x.expect("one model", c, 200)
}

func (x *exercise) content() {
	long := strings.Repeat("abcdefghij", 60)
	c, _ := x.chat(bearer("aigw_loud"), "main/m1", `,"messages":[{"role":"user","content":"`+long+`"}]`)
	x.expect("captured", c, 200)
}

func (x *exercise) attempts() {
	agent := bearer("aigw_agent")
	for _, s := range []struct {
		what   string
		steps  []testutil.Step
		status int
	}{
		{"429 then ok", []testutil.Step{{Status: 429, RetryAfter: "0"}}, 200},
		{"502 then ok", []testutil.Step{{Status: 502}}, 200},
		{"504 then ok", []testutil.Step{{Status: 504}}, 200},
		{"500 then ok", []testutil.Step{{Status: 500}}, 200},
		{"503 twice", []testutil.Step{{Status: 503}, {Status: 503}}, 503},
		{"400", []testutil.Step{{Status: 400}}, 400},
		{"501", []testutil.Step{{Status: 501}}, 501},
		{"dropped then ok", []testutil.Step{{Drop: true}}, 200},
		{"a 101 answer", []testutil.Step{{Switch: true}}, 502},
		{"a stream to a request that isn't one", []testutil.Step{{Stream: true}}, 502},
	} {
		x.main.Script(s.steps...)
		c, _ := x.chat(agent, "main/m1", "")
		x.expect(s.what, c, s.status)
	}
	x.flaky.SetWords(strings.Repeat("x", 4096))
	c, _ := x.chat(agent, "flaky/f1", "")
	x.expect("a response over max_response_body", c, 502)
	x.flaky.SetWords("Hel", "lo", "!")
	c, _ = x.chat(agent, "down/m1", "")
	x.expect("connect error", c, 502)
	x.main.Script(testutil.Step{BreakAfter: 2})
	c, _ = x.chat(agent, "main/m1", `,"stream":true`)
	x.expect("broken stream", c, 200)
	x.slow.Script(testutil.Step{Stall: 2 * time.Second})
	c, _ = x.chat(agent, "slow/m1", "")
	x.expect("request timeout", c, 504)
	x.slow.Script(testutil.Step{StallAfter: 2, StallFor: 2 * time.Second})
	c, _ = x.chat(agent, "slow/m1", `,"stream":true`)
	x.expect("stream idle", c, 200)
	// A client that gives up while the backend thinks.
	x.slow.Script(testutil.Step{Stall: 2 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", x.base+"/v1/chat/completions", strings.NewReader(`{"model":"slow/m1","messages":[]}`))
	req.Header.Set("Authorization", agent)
	req.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	x.waitMetric("the cancelled call", "aigw_requests_total", map[string]string{"outcome": "cancelled"})
}

func (x *exercise) discovery() {
	wait := func(outcome string) {
		x.waitMetric("a "+outcome+" poll", "aigw_discovery_polls_total", map[string]string{"aigw_backend": "flaky", "outcome": outcome})
	}
	x.flaky.SetModels("f1", "f2")
	x.waitMetric("a model added", "aigw_discovery_model_changes_total", map[string]string{"aigw_backend": "flaky", "change": "added"})
	x.flaky.SetModels("f2")
	x.waitMetric("a model removed", "aigw_discovery_model_changes_total", map[string]string{"aigw_backend": "flaky", "change": "removed"})
	x.flaky.FailModels(500)
	wait("bad_status")
	x.flaky.FailModels(0)
	x.flaky.BreakModels("not a model list")
	wait("bad_body")
	x.flaky.BreakModels("")
	x.flaky.StallModels(time.Second)
	wait("timeout")
	x.flaky.StallModels(0)
	x.waitMetric("ghost's connect errors", "aigw_discovery_polls_total", map[string]string{"aigw_backend": "ghost", "outcome": "connect_error"})
}

// aliases runs after discovery, which took flaky's f1 away: the alias to it is missing until f1 comes back.
func (x *exercise) aliases() {
	c, _ := x.chat(bearer("aigw_agent"), "chat", "")
	x.expect("an aliased chat", c, 200)
	c, _ = x.chat(bearer("aigw_restricted"), "slowpoke", "")
	x.expect("an alias of a backend the client may not use, invisible to it", c, 400)
	if v := x.metric("aigw_alias_target_available", map[string]string{"aigw_alias": "vanishing"}); v != 0 {
		x.t.Errorf("vanishing's target was removed, but it's available: %v", v)
	}
	c, _ = x.chat(bearer("aigw_agent"), "vanishing", "")
	x.expect("an alias whose target is missing", c, 404)
	x.flaky.SetModels("f1", "f2")
	x.waitMetric("vanishing's target back", "aigw_alias_target_available", map[string]string{"aigw_alias": "vanishing"})
	c, _ = x.chat(bearer("aigw_agent"), "vanishing", "")
	x.expect("an alias whose target came back", c, 200)
}

// costs reaches every cost decision: priced has a price for p1 and none for p2, and its fake reports a cost when told.
func (x *exercise) costs() {
	agent := bearer("aigw_agent")
	for _, s := range []struct {
		what, model, extra string
		step               testutil.Step
	}{
		{what: "a configured price, with OpenRouter's cache writes", model: "priced/p1", step: testutil.Step{Usage: `{"prompt_tokens":6,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":1,"cache_write_tokens":2}}`}},
		{what: "a price over the backend's cost", model: "priced/p1", step: testutil.Step{Usage: `{"prompt_tokens":4,"completion_tokens":2,"cost":0.5}`}},
		{what: "the backend's cost", model: "priced/p2", step: testutil.Step{Usage: `{"prompt_tokens":4,"completion_tokens":2,"cost":0.5}`}},
		{what: "a malformed cost", model: "priced/p2", step: testutil.Step{Usage: `{"prompt_tokens":4,"completion_tokens":2,"cost":"x"}`}},
		{what: "a price without usage", model: "priced/p1", extra: `,"stream":true`, step: testutil.Step{NoUsage: true}},
		{what: "counts that don't add up", model: "priced/p1", step: testutil.Step{Usage: `{"prompt_tokens":1,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":3}}`}},
	} {
		x.priced.Script(s.step)
		c, _ := x.chat(agent, s.model, s.extra)
		x.expect(s.what, c, 200)
	}
	x.priced.Script(testutil.Step{Status: 400})
	c, _ := x.chat(agent, "priced/p1", "")
	x.expect("a priced call that fails", c, 400)
	x.waitMetric("the costs recorded", "aigw_cost_clamped_total", map[string]string{"aigw_backend": "priced"})
}

// spending uses up a client's spending limit: calls whose cost isn't known count beside it, a backend that bills in
// another currency is refused, and once a call's cost passes the limit, so is the next one. Saves of what was spent
// fail, and recover.
func (x *exercise) spending() {
	spender := bearer("aigw_spender")
	for _, s := range []struct {
		reason, model, extra string
		step                 testutil.Step
		status               int
	}{
		{reason: "no_price", model: "priced/p2", status: 200},
		{reason: "bad_provider_cost", model: "priced/p2", step: testutil.Step{Usage: `{"prompt_tokens":4,"completion_tokens":2,"cost":"x"}`}, status: 200},
		{reason: "no_usage", model: "priced/p1", extra: `,"stream":true`, step: testutil.Step{NoUsage: true}, status: 200},
		{reason: "call_failed", model: "priced/p1", step: testutil.Step{Status: 400}, status: 400},
	} {
		x.priced.Script(s.step)
		c, _ := x.chat(spender, s.model, s.extra)
		x.expect(s.reason, c, s.status)
		x.waitMetric(s.reason, "aigw_client_spending_uncounted_total", map[string]string{"aigw_client": "spender", "reason": s.reason})
	}
	c, _ := x.chat(spender, "main/m1", "")
	x.expect("spending_currency", c, 403)
	x.faulty.FailSpendingSaves(errors.New("disk full"))
	x.priced.Script(testutil.Step{Usage: `{"prompt_tokens":4,"completion_tokens":2,"cost":1.5}`})
	c, _ = x.chat(spender, "priced/p2", "")
	x.expect("a call that passes the limit", c, 200)
	x.waitMetric("the daily limit used up", "aigw_client_spending_ratio", map[string]string{"aigw_client": "spender", "window": "daily"})
	for window, want := range map[string]float64{"daily": 1.5, "weekly": 0.75, "monthly": 0.375} {
		if v := x.metric("aigw_client_spending_ratio", map[string]string{"aigw_client": "spender", "window": window}); v != want {
			x.t.Errorf("%s spending %v, want %v", window, v, want)
		}
	}
	c, body := x.chat(spender, "priced/p1", "")
	x.expect("spending_limit", c, 429)
	if !strings.Contains(body, "insufficient_quota") {
		x.t.Errorf("the refusal's body: %s", body)
	}
	x.waitMetric("spending that can't be saved", "aigw_spending_unsaved_clients", nil)
	x.faulty.FailSpendingSaves(nil)
	for deadline := time.Now().Add(10 * time.Second); x.metric("aigw_spending_unsaved_clients", nil) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			x.t.Fatalf("saves of spending didn't recover\n%s", x.logs)
		}
	}
}

func (x *exercise) sampling() {
	agent := bearer("aigw_agent")
	for _, tp := range []string{
		"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		"00-0af7651916cd43dd8448eb211c80319d-b7ad6b7169203331-00",
	} {
		c, _ := x.do("GET", "/v1/models", agent, "", map[string]string{"traceparent": tp})
		x.expect("traceparent", c, 200)
	}
}

func (x *exercise) cors() {
	pre := func(origin string) map[string]string {
		return map[string]string{"Origin": origin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "authorization"}
	}
	c, _ := x.do("OPTIONS", "/v1/chat/completions", "", "", pre("https://app.example.com"))
	x.expect("allowed preflight", c, 204)
	c, _ = x.do("OPTIONS", "/v1/chat/completions", "", "", pre("https://elsewhere.example.com"))
	x.expect("denied preflight", c, 403)
	c, _ = x.do("GET", "/v1/models", bearer("aigw_agent"), "", map[string]string{"Origin": "https://app.example.com"})
	x.expect("allowed cross-origin request", c, 200)
	c, _ = x.do("GET", "/v1/models", bearer("aigw_agent"), "", map[string]string{"Origin": "https://elsewhere.example.com"})
	x.expect("denied cross-origin request", c, 200)
}

// testUI stands in for the web UI's build, which a test binary built without -tags embed doesn't carry.
var testUI = fstest.MapFS{
	"index.html":         {Data: []byte(`<!doctype html><html><head><title>aigw</title></head><body><div id="root"></div></body></html>`)},
	"assets/app-1a2b.js": {Data: []byte("console.log('aigw')")},
}

// uiDo sends a request to the web UI; it returns the response, its body read and closed.
func (x *exercise) uiDo(method, path, body string, headers map[string]string, cookie *http.Cookie) *http.Response {
	x.t.Helper()
	req, _ := http.NewRequest(method, x.base+path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

// uiLogin logs carol in and returns her session cookie.
func (x *exercise) uiLogin(password string) (int, *http.Cookie) {
	x.t.Helper()
	resp := x.uiDo("POST", "/ui/api/login", `{"username":"carol","password":"`+password+`"}`,
		map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}, nil)
	if len(resp.Cookies()) == 0 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, resp.Cookies()[0]
}

// uiStream is a stream of the web UI's live view, read in the background.
type uiStream struct {
	status int
	cancel context.CancelFunc
	mu     sync.Mutex
	events map[string]int
	done   chan struct{}
}

func (x *exercise) openStream(headers map[string]string, cookie *http.Cookie) *uiStream {
	x.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", x.base+"/ui/api/stream", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		x.t.Fatal(err)
	}
	s := &uiStream{status: resp.StatusCode, cancel: cancel, events: map[string]int{}, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer resp.Body.Close()
		r := sse.NewReader(resp.Body)
		for {
			ev, err := r.Next()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.events[ev.Name]++
			s.mu.Unlock()
		}
	}()
	return s
}

// ended waits for the stream to end.
func (s *uiStream) ended(x *exercise, what string) {
	x.t.Helper()
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		x.t.Errorf("%s: the stream didn't end", what)
	}
}

func (x *exercise) ui() {
	session := func(c *http.Cookie) int { return x.uiDo("GET", "/ui/api/session", "", nil, c).StatusCode }
	x.expect("the UI's page", x.uiDo("GET", "/ui/", "", nil, nil).StatusCode, 200)
	x.expect("a browser at the root", x.uiDo("GET", "/", "", map[string]string{"Sec-Fetch-Mode": "navigate"}, nil).StatusCode, 307)
	code, _ := x.uiLogin("nope")
	x.expect("a wrong UI password", code, 401)
	code, c := x.uiLogin("pw-alice")
	x.expect("a UI login", code, 200)
	x.expect("the session", session(c), 200)
	x.expect("a script's token", x.uiDo("GET", "/ui/api/session", "", map[string]string{"Authorization": bearer("aigw_ui_carol")}, nil).StatusCode, 200)
	x.expect("logout", x.uiDo("POST", "/ui/api/logout", "{}", map[string]string{"Content-Type": "application/json"}, c).StatusCode, 204)
	x.expect("no session", session(c), 401)
	x.expect("a login from another site", x.uiDo("POST", "/ui/api/login", "{}", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}, nil).StatusCode, 403)
	x.expect("a login as a form", x.uiDo("POST", "/ui/api/login", "username=carol", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, nil).StatusCode, 415)
	// Idle past ui.auth.session.idle_timeout (300ms).
	_, c = x.uiLogin("pw-alice")
	time.Sleep(400 * time.Millisecond)
	x.expect("an idle session", session(c), 401)
	// Used every 50ms until it ends at max_lifetime (600ms). On a loaded machine a gap past the idle timeout can end it
	// as idle first, so it's tried until a lifetime's end is counted.
	for try := 0; x.metric("aigw_ui_session_ends_total", map[string]string{"reason": "lifetime"}) < 1; try++ {
		if try == 5 {
			x.t.Error("no session reached its lifetime")
			break
		}
		_, c = x.uiLogin("pw-alice")
		for deadline := time.Now().Add(2 * time.Second); session(c) == 200 && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
	}
	// max_sessions is 1: a second login ends the first.
	_, c1 := x.uiLogin("pw-alice")
	_, c2 := x.uiLogin("pw-alice")
	x.expect("the session pushed out", session(c1), 401)
	x.expect("the newer session", session(c2), 200)

	// Streams: the watcher and this one make ui.stream.max_streams (2), so a third is refused. A script's token has no
	// session, which on a loaded machine could run out (its lifetime is 600ms) while a page's first frame is sent.
	carol := map[string]string{"Authorization": bearer("aigw_ui_carol")}
	s := x.openStream(carol, nil)
	x.expect("a script's stream", s.status, 200)
	x.expect("a stream past the cap", x.openStream(carol, nil).status, 503)
	time.Sleep(300 * time.Millisecond) // a ping or two
	s.cancel()
	s.ended(x, "the stream whose page went")
	x.waitMetric("the page going", "aigw_ui_stream_ends_total", map[string]string{"reason": "client_gone"})
	// A page's stream ends with its session: at logout, or at its lifetime's end if that comes first.
	_, c3 := x.uiLogin("pw-alice")
	s = x.openStream(nil, c3)
	x.expect("a page's stream", s.status, 200)
	_ = x.uiDo("POST", "/ui/api/logout", "{}", map[string]string{"Content-Type": "application/json"}, c3)
	s.ended(x, "the logged out stream")
	x.waitMetric("a stream ending with its session", "aigw_ui_stream_ends_total", map[string]string{"reason": "session_ended"})
}

// consistent checks the live view's totals against the metrics': the same calls, counted twice over.
func (x *exercise) consistent() {
	t := x.t
	tot := x.hub.Totals()
	reg := x.m.Registry()
	for _, o := range observe.RequestOutcomes {
		if got, want := tot.Outcomes[o], int64(testutil.MetricValue(reg, "aigw_requests_total", map[string]string{"outcome": o})); got != want {
			t.Errorf("the live view counts %d requests ending %s, the metrics %d", got, o, want)
		}
	}
	for _, r := range observe.RejectionReasons {
		if r == "unsupported_endpoint" {
			continue // an endpoint that isn't inference, which the live view doesn't list
		}
		want := 0.0
		for _, a := range []string{"openai_chat_completions", "openai_responses", "openai_embeddings", "echo_say"} {
			want += max(0, testutil.MetricValue(reg, "aigw_request_rejections_total", map[string]string{"reason": r, "aigw_api": a}))
		}
		if got := tot.Rejected[r]; got != int64(want) {
			t.Errorf("the live view counts %d inference requests refused for %s, the metrics %v", got, r, want)
		}
	}
	// Embeddings' input tokens are in their own histogram.
	in := testutil.MetricValue(reg, "gen_ai_client_inference_usage_input_tokens_total", nil) +
		testutil.HistogramSum(reg, "gen_ai_client_embeddings_operation_input_tokens", nil)
	out := testutil.MetricValue(reg, "gen_ai_client_inference_usage_output_tokens_total", nil)
	if tot.Tokens.Input != int64(in) || tot.Tokens.Output != int64(out) {
		t.Errorf("tokens: the live view %+v, the metrics input %v, output %v", tot.Tokens, in, out)
	}
	for cur, amount := range tot.Cost {
		if want := testutil.MetricValue(reg, "aigw_cost_total", map[string]string{"currency": cur}); math.Abs(amount-want) > 1e-9 {
			t.Errorf("cost in %s: the live view %v, the metrics %v", cur, amount, want)
		}
	}
}

func (x *exercise) scrapes() {
	c, _ := x.do("GET", "/metrics", bearer("aigw_metrics"), "", nil)
	x.expect("metrics", c, 200)
	c, _ = x.do("GET", "/metrics", "", "", nil)
	x.expect("metrics without a credential", c, 401)
	c, _ = x.do("GET", "/healthz", "", "", nil)
	x.expect("healthz", c, 200)
	c, _ = x.do("GET", "/readyz", "", "", nil)
	x.expect("readyz", c, 200)
	c, _ = x.do("GET", "/nowhere", "", "", nil)
	x.expect("unmatched", c, 404)
	// Let the telemetry queues overflow and the exports run.
	x.waitMetric("dropped spans", "aigw_telemetry_dropped_items_total", map[string]string{"signal": "traces"})
	x.waitMetric("dropped log records", "aigw_telemetry_dropped_items_total", map[string]string{"signal": "logs"})
	x.waitMetric("a failed trace export", "aigw_telemetry_exports_total", map[string]string{"signal": "traces", "outcome": "error"})
	x.waitMetric("a failed log export", "aigw_telemetry_exports_total", map[string]string{"signal": "logs", "outcome": "error"})
}

// asAdmin and asViewer are the headers of carol, an admin, and dave, a viewer, as scripts send them.
var (
	asAdmin  = map[string]string{"Authorization": "Bearer aigw_ui_carol", "Content-Type": "application/json"}
	asViewer = map[string]string{"Authorization": "Bearer aigw_ui_dave", "Content-Type": "application/json"}
)

// uiBody is uiDo's status and body.
func (x *exercise) uiBody(method, path, body string, headers map[string]string) (int, string) {
	x.t.Helper()
	req, _ := http.NewRequest(method, x.base+path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// reset resets the live view first, before any traffic, so the totals still match Prometheus's at the end.
func (x *exercise) reset() {
	x.expect("a viewer's reset", x.uiDo("POST", "/ui/api/live/reset", "{}", asViewer, nil).StatusCode, 403)
	x.expect("a reset", x.uiDo("POST", "/ui/api/live/reset", "{}", asAdmin, nil).StatusCode, 204)
}

// admin makes, changes and deletes a client through the UI's API, as an admin and as a viewer, touching every action
// and result; the client's credentials work, and stop working, at once.
func (x *exercise) admin() {
	do := func(h map[string]string, method, path, body string) int {
		c, _ := x.uiBody(method, "/ui/api"+path, body, h)
		return c
	}
	x.expect("a generated password", do(asAdmin, "POST", "/credentials/generate", `{"kind":"password"}`), 200)
	x.expect("a generated pin", do(asAdmin, "POST", "/credentials/generate", `{"kind":"pin"}`), 400)
	x.expect("a client", do(asAdmin, "POST", "/clients", `{"name":"ci","backends":["main"],"token":{"token":"aigw_ci"},"basic":{"username":"ci","password":"pw-ci"}}`), 201)
	c, _ := x.chat(bearer("aigw_ci"), "main/m1", "")
	x.expect("the new client's token", c, 200)
	c, _ = x.chat(basic("ci", "pw-ci"), "main/m1", "")
	x.expect("the new client's password", c, 200)
	x.expect("a taken name", do(asAdmin, "POST", "/clients", `{"name":"ci","token":{"token":"aigw_ci9"}}`), 409)
	x.expect("an invalid client", do(asAdmin, "POST", "/clients", `{"name":"bad","backends":[],"token":{"token":"aigw_bad"}}`), 400)
	x.expect("a viewer's delete", do(asViewer, "DELETE", "/clients/ci?revision=1", "{}"), 403)
	x.expect("a stale update", do(asAdmin, "PATCH", "/clients/ci", `{"revision":9,"enabled":false}`), 409)
	x.expect("disable", do(asAdmin, "PATCH", "/clients/ci", `{"revision":1,"enabled":false}`), 200)
	c, _ = x.chat(bearer("aigw_ci"), "main/m1", "")
	x.expect("a disabled client's token", c, 401)
	c, _ = x.chat(basic("ci", "pw-ci"), "main/m1", "")
	x.expect("a disabled client's cached password", c, 401)
	x.expect("enable", do(asAdmin, "PATCH", "/clients/ci", `{"revision":2,"enabled":true}`), 200)
	_, body := x.uiBody("POST", "/ui/api/clients/ci/tokens", `{"token":"aigw_ci2","label":"rotation"}`, asAdmin)
	var added struct {
		Tokens []struct{ ID, Label string } `json:"tokens"`
	}
	_ = json.Unmarshal([]byte(body), &added)
	if len(added.Tokens) != 2 {
		x.t.Fatalf("adding a token: %s", body)
	}
	x.expect("revoking no token", do(asAdmin, "DELETE", "/clients/ci/tokens/nope", "{}"), 404)
	x.expect("revoking the first token", do(asAdmin, "DELETE", "/clients/ci/tokens/"+added.Tokens[0].ID, "{}"), 200)
	c, _ = x.chat(bearer("aigw_ci"), "main/m1", "")
	x.expect("a revoked token", c, 401)
	x.expect("a new password", do(asAdmin, "PUT", "/clients/ci/basic", `{"username":"ci","password":"pw-ci-2"}`), 200)
	x.expect("no password", do(asAdmin, "DELETE", "/clients/ci/basic", "{}"), 200)
	x.expect("an export", do(asAdmin, "GET", "/clients/ci/export", ""), 200)
	x.faulty.FailClientWrites(errors.New("disk full"))
	x.expect("a change the store can't write", do(asAdmin, "PATCH", "/clients/ci", `{"revision":7,"description":"x"}`), 503)
	x.faulty.FailClientWrites(nil)
	x.models(do)
	x.expect("the audit", do(asAdmin, "GET", "/audit", ""), 200)
	// A client that made no calls is deleted: a deleted client's series go, and with them its calls' counts, which the
	// live view keeps.
	x.expect("another client", do(asAdmin, "POST", "/clients", `{"name":"tmp","token":{"token":"aigw_tmp"}}`), 201)
	x.expect("delete", do(asAdmin, "DELETE", "/clients/tmp?revision=1", "{}"), 204)
}

// models restricts the client the admin made to some of its backend's models: the preview of the draft shows exactly
// what the client's model list holds once it's saved, and a model the restriction leaves out answers as a missing one.
func (x *exercise) models(do func(h map[string]string, method, path, body string) int) {
	const draft = `"backends":["main"],"models":{"exclude":["main/e1"]}`
	x.expect("a viewer's preview", do(asViewer, "POST", "/clients/preview-models", `{}`), 403)
	x.expect("an invalid preview", do(asAdmin, "POST", "/clients/preview-models", `{"models":{"exclude":["nowhere/x"]}}`), 400)
	c, body := x.uiBody("POST", "/ui/api/clients/preview-models", "{"+draft+"}", asAdmin)
	x.expect("a preview", c, 200)
	var preview struct {
		Visible []struct{ ID string } `json:"visible"`
	}
	_ = json.Unmarshal([]byte(body), &preview)
	x.expect("a restriction", do(asAdmin, "PATCH", "/clients/ci", `{"revision":7,`+draft+`}`), 200)
	c, body = x.do("GET", "/v1/models", bearer("aigw_ci2"), "", nil)
	var list struct {
		Data []struct{ ID string } `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &list)
	if c != 200 || len(list.Data) == 0 || fmt.Sprint(list.Data) != fmt.Sprint(preview.Visible) {
		x.t.Errorf("the preview showed %v; the saved client's list is %v (%d)", preview.Visible, list.Data, c)
	}
	c, _ = x.chat(bearer("aigw_ci2"), "main/e1", "")
	x.expect("model_not_allowed", c, 404)
	c, _ = x.chat(bearer("aigw_ci2"), "main/m1", "")
	x.expect("a model the restriction lets through", c, 200)
}

// kept makes the kept view's saves fail until more requests wait than the ring holds, so the oldest are dropped, then
// lets a save through.
func (x *exercise) kept() {
	x.faulty.FailLiveSaves(errors.New("disk full"))
	x.waitMetric("a failed save", "aigw_store_operations_total", map[string]string{"operation": "live_save", "outcome": "error"})
	for range 6 {
		c, _ := x.chat(bearer("aigw_agent"), "main/m1", "")
		x.expect("a chat call while saves fail", c, 200)
	}
	x.waitMetric("requests dropped unsaved", "aigw_ui_persist_dropped_total", nil)
	saved := x.metric("aigw_ui_persist_last_save_timestamp_seconds", nil)
	x.faulty.FailLiveSaves(nil)
	for deadline := time.Now().Add(10 * time.Second); x.metric("aigw_ui_persist_pending", nil) > 0 || x.metric("aigw_ui_persist_last_save_timestamp_seconds", nil) < saved; {
		if time.Now().After(deadline) {
			x.t.Fatalf("saves didn't recover\n%s", x.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// store takes the store down, as a full disk would, then hangs a ping, then lets it recover: aigw refuses everything
// but the web UI while it's down, fails both probes, and serves again once a ping succeeds.
func (x *exercise) store() {
	x.faulty.FailPings(errors.New("disk full"))
	for deadline := time.Now().Add(10 * time.Second); ; {
		if c, _ := x.do("GET", "/healthz", "", "", nil); c == 503 {
			break
		}
		if time.Now().After(deadline) {
			x.t.Fatalf("the store didn't go down\n%s", x.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, body := x.chat(bearer("aigw_agent"), "main/m1", "")
	x.expect("a chat call while the store is down", code, 503)
	if !strings.Contains(body, "store_unavailable") {
		x.t.Errorf("the refusal's body: %s", body)
	}
	for _, p := range []struct{ what, path, authz string }{
		{"metrics", "/metrics", bearer("aigw_metrics")},
		{"healthz", "/healthz", ""},
		{"readyz", "/readyz", ""},
		{"an unknown path", "/nowhere", ""},
		{"the root, not a browser", "/", ""},
	} {
		c, _ := x.do("GET", p.path, p.authz, "", nil)
		x.expect(p.what+" while the store is down", c, 503)
	}
	c, _ := x.do("OPTIONS", "/v1/chat/completions", "", "", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "POST"})
	x.expect("a preflight while the store is down", c, 503)
	x.expect("the UI while the store is down", x.uiDo("GET", "/ui/api/session", "", map[string]string{"Authorization": bearer("aigw_ui_carol")}, nil).StatusCode, 200)
	x.expect("a browser at the root while the store is down", x.uiDo("GET", "/", "", map[string]string{"Sec-Fetch-Mode": "navigate"}, nil).StatusCode, 307)
	x.expect("an admin's change while the store is down", x.uiDo("POST", "/ui/api/clients", `{"name":"x"}`, asAdmin, nil).StatusCode, 503)
	// A ping that hangs past store.ping_timeout counts as failed too.
	release := x.faulty.HangPings()
	x.faulty.FailPings(nil)
	x.waitMetric("a ping timing out", "aigw_store_operations_total", map[string]string{"operation": "ping", "outcome": "timeout"})
	release()
	// The downtime is counted, in seconds, once the store is back; this one lasts well under a second.
	for deadline := time.Now().Add(10 * time.Second); x.metric("aigw_store_down_seconds_total", nil) <= 0; {
		if time.Now().After(deadline) {
			x.t.Fatalf("timed out waiting for the store to come back\n%s", x.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, _ = x.do("GET", "/healthz", "", "", nil)
	x.expect("healthz once the store is back", c, 200)
	c, _ = x.do("GET", "/readyz", "", "", nil)
	x.expect("readyz once the store is back", c, 200)
	c, _ = x.chat(bearer("aigw_agent"), "main/m1", "")
	x.expect("a chat call once the store is back", c, 200)
}

func (x *exercise) shutdown() {
	defer x.watcher.ended(x, "the watcher at shutdown")
	x.main.Script(testutil.Step{StallAfter: 1, StallFor: 10 * time.Second})
	req, _ := http.NewRequest("POST", x.base+"/v1/chat/completions", strings.NewReader(`{"model":"main/m1","stream":true,"messages":[]}`))
	req.Header.Set("Authorization", bearer("aigw_agent"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	_, _ = resp.Body.Read(buf)
	if err := x.stop(); err != nil {
		x.t.Fatal(err)
	}
}

// labelSets are the fixed label value sets every value of which must have been seen, by metric and label.
func labelSets() map[string]map[string][]string {
	return map[string]map[string][]string{
		"aigw_requests_total":                  {"outcome": observe.RequestOutcomes},
		"http_server_request_duration_seconds": {"http_request_method": {"GET", "POST", "OPTIONS", server.Other}, "http_route": {"/", "/ui/", "/ui/api/login", "/ui/api/session", "/ui/api/logout"}},
		"aigw_cost_decisions_total":            {"decision": observe.CostDecisions},
		"aigw_cost_total":                      {"source": observe.CostSources},
		"aigw_request_rejections_total":        {"reason": observe.RejectionReasons},
		"aigw_upstream_attempts_total":         {"outcome": observe.AttemptOutcomes},
		"aigw_upstream_retries_total":          {"reason": observe.RetryReasons},
		"aigw_discovery_polls_total":           {"outcome": observe.PollOutcomes},
		"aigw_telemetry_exports_total":         {"signal": observe.Signals, "outcome": {"ok", "error"}},
		"aigw_telemetry_dropped_items_total":   {"signal": observe.Signals},
		"aigw_content_captured_total":          {"signal": observe.ContentSignals},
		"aigw_content_truncated_total":         {"signal": observe.ContentSignals},
		"aigw_genai_events_total":              {"event": observe.GenAIEvents},
		"aigw_trace_sampling_decisions_total":  {"decision": {"record", "drop"}, "parent": {"none", "sampled", "not_sampled"}},
		"aigw_auth_attempts_total":             {"result": auth.Results, "scheme": auth.Schemes, "realm": {auth.RealmAPI, auth.RealmMetrics, auth.RealmUI}},
		"aigw_ui_session_ends_total":           {"reason": observe.UISessionEndReasons},
		// unknown_host needs a UI without auth, which this config can't have beside its users: internal/webapi's tests
		// cover it.
		"aigw_ui_refused_total":         {"reason": {"cross_site", "not_json", "unauthenticated"}},
		"aigw_ui_streams_refused_total": {"reason": observe.UIStreamRefusals},
		// slow and write_timeout need a page that stops reading until the socket's buffers fill: internal/webapi's tests
		// cover them.
		"aigw_ui_stream_ends_total":              {"reason": {"client_gone", "session_ended", "shutdown"}},
		"aigw_ui_stream_events_total":            {"event": observe.UIEvents},
		"aigw_auth_cache_lookups_total":          {"result": {"hit", "miss"}},
		"aigw_auth_cache_evictions_total":        {"reason": observe.AuthCacheEvictionReasons},
		"aigw_upstream_connections_total":        {"reused": {"true", "false"}},
		"aigw_upstream_connect_duration_seconds": {"phase": {"dns", "connect", "tls"}},
		"aigw_discovery_model_changes_total":     {"change": {"added", "removed"}},
		"aigw_cors_requests_total":               {"kind": {"preflight", "request"}, "result": {"allowed", "denied"}},
		// aigw_client_spending_ratio's windows are checked where they're used up: a day may end before this looks.
		"aigw_client_spending_uncounted_total": {"reason": observe.UncountedReasons},
		// sessions_clear needs store.sessions off (TestLiveViewKeptAcrossRestart), and spending_clear store.spending off
		// (TestSpendingAcrossRestarts); backup an existing store with
		// migrations to apply, locked a second aigw on the store, and conflict and not_found a change the directory
		// didn't already refuse, such as another instance's (internal/store's tests).
		"aigw_store_operations_total": {"operation": {
			"open", "migrate", "ping", "live_load", "live_save", "live_reset", "sessions_load", "sessions_save", "clients_load",
			"clients_revision", "client_create", "client_update", "client_delete", "audit_record", "audit_read", "audit_prune",
			"spending_load", "spending_save",
		}, "outcome": {"ok", "error", "timeout"}},
		"aigw_ui_actions_total":    {"action": observe.UIActions, "result": observe.UIActionResults},
		"aigw_store_refused_total": {"surface": observe.StoreSurfaces},
	}
}

func (x *exercise) check() {
	t := x.t
	reg := x.m.Registry()
	for _, d := range x.m.Defs() {
		if why, ok := exempt[d.Name]; ok {
			t.Logf("exempt: %s (%s)", d.Name, why)
			continue
		}
		v := testutil.MetricValue(reg, d.Name, nil)
		switch {
		case v < 0:
			t.Errorf("%s has no series", d.Name)
		case d.Type != "gauge" && v == 0:
			t.Errorf("%s was never touched", d.Name)
		}
	}
	for name, labels := range labelSets() {
		for label, values := range labels {
			for _, value := range values {
				if v := testutil.MetricValue(reg, name, map[string]string{label: value}); v <= 0 {
					t.Errorf("%s{%s=%q} was never touched", name, label, value)
				}
			}
		}
	}
	if t.Failed() {
		t.Logf("logs:\n%s", tail(x.logs.String(), 4000))
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// echoModule is a test-only API with one endpoint and no backend that speaks it, for the no_translator refusal.
type echoModule struct{}

func (echoModule) Name() string           { return "echo" }
func (e echoModule) Inbound() api.Inbound { return e }
func (echoModule) Outbound() api.Outbound { return nil }
func (echoModule) Endpoints() []api.Endpoint {
	return []api.Endpoint{{Name: "echo_say", Method: http.MethodPost, Path: "/echo/v1/say", Kind: api.KindInference, Operation: api.OpChat, Op: "say"}}
}

func (echoModule) Credential(r *http.Request) auth.Credential {
	return auth.Credential{Scheme: auth.SchemeBearer, Token: r.Header.Get("X-Echo-Key")}
}

func (echoModule) Parse(ep api.Endpoint, b []byte) (*api.Request, *api.Error) {
	var e struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(b, &e)
	return &api.Request{API: "echo", Endpoint: ep, Model: e.Model}, nil
}

func (echoModule) WriteError(w http.ResponseWriter, e *api.Error, _ string) { w.WriteHeader(e.Status) }
func (echoModule) WriteModels(http.ResponseWriter, []api.ListedModel)       {}
func (echoModule) WriteModel(http.ResponseWriter, api.ListedModel)          {}
func (echoModule) NewPresenter(*api.Request, api.PresentOptions) api.Presenter {
	return nil
}
