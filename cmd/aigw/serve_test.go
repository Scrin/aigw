package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/server"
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

// startServer runs aigw serve with the config yaml, and returns its addresses and a stop function.
func startServer(t *testing.T, yaml string) (apiAddr, metricsAddr string, logs *syncBuffer, stop func() error) {
	t.Helper()
	a, logs, stop := startServerWith(t, yaml, hooks{})
	return a.API, a.Metrics, logs, stop
}

// startServerWith runs aigw serve with the config yaml and hooks, and returns its addresses and a stop function.
func startServerWith(t *testing.T, yaml string, h hooks) (server.Addrs, *syncBuffer, func() error) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "aigw.yaml")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	addrs := make(chan server.Addrs, 1)
	done := make(chan error, 1)
	e := config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}
	h.listening = func(a server.Addrs) { addrs <- a }
	go func() {
		done <- runServer(ctx, file, e, logs, h)
	}()
	var got server.Addrs
	select {
	case got = <-addrs:
	case err := <-done:
		cancel()
		t.Fatalf("server stopped: %v\n%s", err, logs)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("server didn't start")
	}
	return got, logs, func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("server didn't stop")
			return nil
		}
	}
}

func get(t *testing.T, url, authz string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func testConfig(metricsHash string) string {
	return `
server: { listen: "127.0.0.1:0", readiness: always }
clients: [{ name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }]
metrics: { auth: { bearer_token_hashes: ["` + metricsHash + `"] } }
backends: [{ name: b, apis: { openai: { base_url: "http://127.0.0.1:1/v1" } } }]
logging: { level: debug }
`
}

func TestServeProbesAndMetrics(t *testing.T) {
	api, _, logs, stop := startServer(t, testConfig(auth.HashToken("aigw_metrics")))
	base := "http://" + api
	if code, h, body := get(t, base+"/healthz", ""); code != 200 || body != "ok\n" || h.Get("X-Trace-Id") != "" {
		t.Errorf("healthz: %d %q, trace id %q (probes aren't traced by default)", code, body, h.Get("X-Trace-Id"))
	}
	if code, _, _ := get(t, base+"/readyz", ""); code != 200 {
		t.Errorf("readyz: %d", code)
	}
	if code, h, _ := get(t, base+"/metrics", ""); code != 401 || !strings.Contains(h.Get("WWW-Authenticate"), "Bearer") {
		t.Errorf("metrics without a credential: %d %v", code, h)
	}
	if code, _, _ := get(t, base+"/metrics", "Bearer aigw_client"); code != 401 {
		t.Errorf("metrics with a client's token: %d", code)
	}
	code, _, body := get(t, base+"/metrics", "Bearer aigw_metrics")
	if code != 200 {
		t.Fatalf("metrics: %d", code)
	}
	for _, want := range []string{
		`aigw_build_info{`, `aigw_auth_attempts_total{realm="metrics",result="unknown",scheme="bearer"} 1`,
		`aigw_auth_attempts_total{realm="metrics",result="missing",scheme="none"} 1`,
		`aigw_config_info{hash="`, `aigw_log_messages_total{component="main",level="NOTICE"}`,
		`http_server_request_duration_seconds_count{http_request_method="GET",http_response_status_code="200",http_route="/healthz"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if code, h, _ := get(t, base+"/nowhere", ""); code != 404 || len(h.Get("X-Trace-Id")) != 32 || !strings.HasPrefix(h.Get("Traceresponse"), "00-") {
		t.Errorf("unmatched: %d, headers %v", code, h)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"msg":"stopped"`) {
		t.Errorf("logs: %s", logs)
	}
}

func TestServeSeparateMetricsListener(t *testing.T) {
	cfg := strings.Replace(testConfig(auth.HashToken("aigw_metrics")), "metrics: { auth:", `metrics: { listen: "127.0.0.1:0", auth:`, 1)
	api, metricsAddr, _, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	if code, _, _ := get(t, "http://"+api+"/metrics", "Bearer aigw_metrics"); code != 404 {
		t.Errorf("/metrics on the API listener: %d", code)
	}
	if code, _, _ := get(t, "http://"+metricsAddr+"/metrics", "Bearer aigw_metrics"); code != 200 {
		t.Errorf("/metrics on its own listener: %d", code)
	}
}

func TestServeOpenMetricsWarns(t *testing.T) {
	cfg := strings.Replace(testConfig(""), `metrics: { auth: { bearer_token_hashes: [""] } }`, "metrics: { auth: none }", 1)
	api, _, logs, stop := startServer(t, cfg)
	if code, _, body := get(t, "http://"+api+"/metrics", ""); code != 200 || !strings.Contains(body, `aigw_config_relaxed_security{aigw_backend="",setting="metrics_auth_none"} 1`) {
		t.Errorf("open metrics: %d", code)
	}
	_ = stop()
	if !strings.Contains(logs.String(), "security relaxation") {
		t.Error("no warning about the open /metrics")
	}
}

func TestServeRefusesBadSecrets(t *testing.T) {
	cfg := strings.Replace(testConfig(auth.HashToken("m")), `apis: { openai: { base_url: "http://127.0.0.1:1/v1" } } }]`,
		`apis: { openai: { base_url: "http://127.0.0.1:1/v1" } }, auth: { bearer: { token_env: MISSING_TOKEN } } }]`, 1)
	dir := t.TempDir()
	file := filepath.Join(dir, "aigw.yaml")
	_ = os.WriteFile(file, []byte(cfg), 0o600)
	err := runServer(context.Background(), file, config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}, io.Discard, hooks{})
	if err == nil || !strings.Contains(err.Error(), "MISSING_TOKEN") {
		t.Errorf("%v", err)
	}
}

func TestCommands(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, nil, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "aigw ") {
		t.Errorf("version: %d %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"version", "--notices"}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "Third-party notices") {
		t.Errorf("notices: %d", code)
	}
	out.Reset()
	if code := run([]string{"hash"}, strings.NewReader("hunter2\n"), &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("hash: %d %q %q", code, out.String(), errOut.String())
	}
	h, err := auth.ParseHash(strings.TrimSpace(out.String()))
	if err != nil || !h.Verify("hunter2") {
		t.Errorf("hash doesn't verify: %v", err)
	}
	out.Reset()
	if code := run([]string{"token"}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "sha256:") {
		t.Errorf("token: %d", code)
	}
	if code := run([]string{"bogus"}, nil, &out, &errOut); code != 2 {
		t.Errorf("unknown command: %d", code)
	}
}

func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "aigw.yaml")
	_ = os.WriteFile(file, []byte(testConfig(auth.HashToken("m"))), 0o600)
	var out, errOut bytes.Buffer
	if code := run([]string{"check-config", "--config", file}, nil, &out, &errOut); code != 0 {
		t.Fatalf("check-config: %d %s", code, errOut.String())
	}
	for _, want := range []string{"is valid", "server.listen", "config", "backends[b].effective.timeouts.request", "telemetry.traces.enabled", "propagators"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("check-config output lacks %q", want)
		}
	}
	_ = os.WriteFile(file, []byte("nonsense: 1\n"), 0o600)
	if code := run([]string{"check-config", "--config", file}, nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "nonsense") {
		t.Errorf("bad config: %d %s", code, errOut.String())
	}
}
