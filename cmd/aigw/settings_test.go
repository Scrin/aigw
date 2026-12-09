package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/testutil"
)

// settingsConfig is a config with one client (token aigw_client), open /metrics and the fake as backend "fake".
// extra may replace the server and metrics blocks.
func settingsConfig(fake *testutil.Fake, extra, backendExtra string) string {
	head := ""
	if !strings.Contains(extra, "server:") {
		head += "server: { listen: \"127.0.0.1:0\" }\n"
	}
	if !strings.Contains(extra, "metrics:") {
		head += "metrics: { auth: none }\n"
	}
	return head + `
clients: [{ name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }]
backends:
  - name: fake
    apis: { openai: { base_url: "` + fake.BaseURL() + `" } }
` + backendExtra + extra
}

func waitReady(t *testing.T, base, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code, _, _ := get(t, base+path, ""); code == 200 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer aigw_client")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestSettingBasePathAndPaths(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, _, stop := startServer(t, settingsConfig(fake, `server: { listen: "127.0.0.1:0", base_path: /gw, paths: { healthz: /live, readyz: /ready } }`+"\n", ""))
	defer func() { _ = stop() }()
	base := "http://" + api
	waitReady(t, base, "/gw/ready")
	if code, _, _ := get(t, base+"/gw/live", ""); code != 200 {
		t.Errorf("/gw/live: %d", code)
	}
	if code, _, _ := get(t, base+"/healthz", ""); code != 404 {
		t.Errorf("/healthz outside the base path: %d", code)
	}
	if code, _, _ := get(t, base+"/gw/v1/models", "Bearer aigw_client"); code != 200 {
		t.Errorf("/gw/v1/models: %d", code)
	}
	if code, _, _ := get(t, base+"/gw/metrics", ""); code != 200 {
		t.Errorf("/gw/metrics: %d", code)
	}
}

func TestSettingTraceHeadersRealmAndProbeTracing(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, _, stop := startServer(t, settingsConfig(fake, `
server: { listen: "127.0.0.1:0", trace_headers: { traceresponse: false, x_trace_id: true } }
auth: { realm: gateway }
telemetry: { traces: { probes: true } }
`, ""))
	defer func() { _ = stop() }()
	base := "http://" + api
	code, h, _ := get(t, base+"/healthz", "")
	if code != 200 || len(h.Get("X-Trace-Id")) != 32 || h.Get("Traceresponse") != "" {
		t.Errorf("probe headers with probes traced and traceresponse off: %v", h)
	}
	_, h, _ = get(t, base+"/v1/models", "")
	if !strings.Contains(h.Get("WWW-Authenticate"), `realm="gateway"`) {
		t.Errorf("realm: %q", h.Get("WWW-Authenticate"))
	}
}

func TestSettingReadinessAlways(t *testing.T) {
	cfg := `
server: { listen: "127.0.0.1:0", readiness: always }
clients: [{ name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }]
metrics: { auth: none }
backends: [{ name: gone, apis: { openai: { base_url: "http://` + closedPort(t) + `/v1" } } }]
`
	api, _, _, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	if code, _, _ := get(t, "http://"+api+"/readyz", ""); code != 200 {
		t.Errorf("readiness always, with no backend discovered: %d", code)
	}
}

func TestSettingLabelsAndNativeHistograms(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "aigw.yaml")
	_ = os.WriteFile(file, []byte(settingsConfig(fake, "server: { listen: \"127.0.0.1:0\" }\nmetrics: { auth: none, native_histograms: true, labels: { client: false } }\n", "")), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	addrs, mch, done := make(chan string, 1), make(chan *metrics.Metrics, 1), make(chan error, 1)
	go func() {
		done <- runServer(ctx, file, config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}, io.Discard, hooks{
			listening: func(a server.Addrs) { addrs <- a.API }, metrics: func(m *metrics.Metrics) { mch <- m },
		})
	}()
	var m *metrics.Metrics
	var base string
	for m == nil || base == "" {
		select {
		case m = <-mch:
		case a := <-addrs:
			base = "http://" + a
		case err := <-done:
			t.Fatalf("server stopped: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("server didn't start")
		}
	}
	defer cancel()
	waitReady(t, base, "/readyz")
	if code, _ := post(t, base+"/v1/chat/completions", `{"model":"fake/m1","messages":[]}`); code != 200 {
		t.Fatalf("chat: %d", code)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_requests_total", map[string]string{"aigw_client": "", "outcome": "ok"}); v != 1 {
		t.Errorf("with labels.client off the client label should be empty: %v", v)
	}
	families, _ := m.Registry().Gather()
	native := false
	for _, f := range families {
		if f.GetName() == "gen_ai_client_inference_duration_seconds" {
			for _, s := range f.GetMetric() {
				if s.GetHistogram().Schema != nil {
					native = true
				}
			}
		}
	}
	if !native {
		t.Error("native_histograms didn't make native histograms")
	}
}

func TestSettingProxyURL(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	var hits atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		out, _ := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), r.Body)
		out.Header = r.Header.Clone()
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxy.Close()
	api, _, _, stop := startServer(t, settingsConfig(fake, "", "    proxy_url: \""+proxy.URL+"\"\n"))
	defer func() { _ = stop() }()
	base := "http://" + api
	waitReady(t, base, "/readyz")
	if code, _ := post(t, base+"/v1/chat/completions", `{"model":"fake/m1","messages":[]}`); code != 200 {
		t.Fatalf("chat through the proxy: %d", code)
	}
	if hits.Load() < 2 {
		t.Errorf("the proxy saw %d requests; discovery and the call should both go through it", hits.Load())
	}
}

func TestSettingForwardUsageAndLogging(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, logs, stop := startServer(t, settingsConfig(fake, `
streaming: { forward_usage: always }
logging: { format: text, request_line: false }
`, ""))
	base := "http://" + api
	waitReady(t, base, "/readyz")
	_, body := post(t, base+"/v1/chat/completions", `{"model":"fake/m1","stream":true,"messages":[]}`)
	if !strings.Contains(body, `"usage":{`) {
		t.Errorf("forward_usage always didn't pass the usage chunk:\n%s", body)
	}
	_ = stop()
	out := logs.String()
	if strings.Contains(out, "msg=request") || strings.Contains(out, `"msg":"request"`) {
		t.Error("a request line was written with request_line off")
	}
	if !strings.Contains(out, "level=NOTICE msg=starting") {
		t.Errorf("not the text format:\n%s", out)
	}
}

func TestSettingAliasesAndAliasLabel(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, logs, stop := startServer(t, settingsConfig(fake, `metrics: { auth: none, labels: { alias: false } }
aliases: [{ name: chat, target: fake/m1 }]
`, ""))
	defer func() { _ = stop() }()
	base := "http://" + api
	waitReady(t, base, "/readyz")
	code, body := post(t, base+"/v1/chat/completions", `{"model":"chat","messages":[]}`)
	if code != 200 || fake.Last().Body["model"] != "m1" || !strings.Contains(body, `"model":"chat"`) {
		t.Fatalf("aliased chat: %d %s (backend got %v)", code, body, fake.Last().Body["model"])
	}
	_, _, list := get(t, base+"/v1/models", "Bearer aigw_client")
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(list), &models); err != nil || len(models.Data) != 2 || models.Data[0].ID != "chat" {
		t.Errorf("chat should be listed first: %s", list)
	}
	var m string
	for deadline := time.Now().Add(5 * time.Second); ; {
		_, _, m = get(t, base+"/metrics", "")
		if strings.Contains(m, `aigw_requests_total{aigw_alias="",aigw_api="openai_chat_completions",aigw_backend="fake",aigw_client="c",outcome="ok"} 1`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request was never counted without its alias:\n%s", m)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(m, `aigw_alias="chat",aigw_api=`) {
		t.Error("with labels.alias off the request metrics carry no alias")
	}
	for _, want := range []string{
		`aigw_alias_target_available{aigw_alias="chat",aigw_backend="fake"} 1`,
		`aigw_alias_info{aigw_alias="chat",aigw_backend="fake",gen_ai_request_model="m1"} 1`,
		`aigw_config_aliases 1`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if !strings.Contains(logs.String(), `"aliases":1`) || !strings.Contains(logs.String(), `"model":"fake/m1","alias":"chat"`) {
		t.Errorf("the startup line counts aliases and the request line names the real model and the alias:\n%s", logs.String())
	}
}

func TestSettingCosts(t *testing.T) {
	fake, eu := testutil.NewFake("m1"), testutil.NewFake("m1")
	defer fake.Close()
	defer eu.Close()
	cfg := func(costs string) string {
		return `
server: { listen: "127.0.0.1:0" }
clients:
  - { name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }
  - { name: hidden, bearer_token_hashes: ["` + auth.HashToken("aigw_hidden") + `"], costs: { responses: false } }
metrics: { auth: none, buckets: { cost: [0.5] } }
` + costs + `
backends:
  - name: fake
    apis: { openai: { base_url: "` + fake.BaseURL() + `" } }
    costs: { prices: [{ model: m1, input: 1000, output: 2000 }] }
  - name: eu
    apis: { openai: { base_url: "` + eu.BaseURL() + `" } }
    costs: { currency: EUR, prices: [{ model: "*", input: 1, output: 1 }] }
`
	}
	chat := func(base, token, model string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r struct {
			Usage map[string]any `json:"usage"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&r)
		return r.Usage
	}

	api, _, logs, stop := startServer(t, cfg("costs: { currency: GBP }"))
	base := "http://" + api
	waitReady(t, base, "/readyz")
	// The fake reports 10 input and 5 output tokens: at 1000 and 2000 per million, 0.02 in the global currency.
	if u := chat(base, "aigw_client", "fake/m1"); u["cost"] != 0.02 || u["cost_currency"] != "GBP" {
		t.Errorf("costs.currency for a backend without its own: %v", u)
	}
	if u := chat(base, "aigw_client", "eu/m1"); u["cost_currency"] != "EUR" {
		t.Errorf("backends[].costs.currency: %v", u)
	}
	if u := chat(base, "aigw_hidden", "fake/m1"); u["cost"] != nil || u["cost_currency"] != nil {
		t.Errorf("clients[].costs.responses: false: %v", u)
	}
	_, _, list := get(t, base+"/v1/models", "Bearer aigw_client")
	if !strings.Contains(list, `"currency":"GBP"`) || !strings.Contains(list, `"prompt":"0.001"`) {
		t.Errorf("backends[].costs.prices in the model list: %s", list)
	}
	var m string
	for deadline := time.Now().Add(5 * time.Second); ; {
		_, _, m = get(t, base+"/metrics", "")
		if strings.Contains(m, `le="0.5"`) && strings.Contains(m, `aigw_operation_cost_bucket`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metrics.buckets.cost: no aigw_operation_cost bucket at 0.5:\n%s", m)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"costs":true,"prices":2,"currencies":["EUR","GBP"]`) {
		t.Errorf("the startup line: %s", logs.String())
	}

	api, _, _, stop = startServer(t, cfg("costs: { enabled: false }"))
	defer func() { _ = stop() }()
	base = "http://" + api
	waitReady(t, base, "/readyz")
	if u := chat(base, "aigw_client", "fake/m1"); u["cost"] != nil || u["cost_currency"] != nil {
		t.Errorf("costs.enabled: false: %v", u)
	}
	if _, _, m := get(t, base+"/metrics", ""); strings.Contains(m, "aigw_cost_decisions_total{") {
		t.Error("costs.enabled: false records no cost decisions")
	}
}

func TestSettingMaxResponseBody(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	fake.SetWords(strings.Repeat("x", 4096))
	api, _, _, stop := startServer(t, settingsConfig(fake, "max_response_body: 1KiB\n", ""))
	defer func() { _ = stop() }()
	base := "http://" + api
	waitReady(t, base, "/readyz")
	if code, body := post(t, base+"/v1/chat/completions", `{"model":"fake/m1","messages":[]}`); code != 502 || !strings.Contains(body, "response_too_large") {
		t.Errorf("a response over max_response_body: %d %s", code, body)
	}
}

func TestSettingConnectionTimeouts(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, _, stop := startServer(t, settingsConfig(fake, `server: { listen: "127.0.0.1:0", request_body_timeout: 200ms, write_timeout: 200ms }`+"\n", ""))
	defer func() { _ = stop() }()
	waitReady(t, "http://"+api, "/readyz")
	conn, err := net.Dial("tcp", api)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// A body announced and never sent: the connection goes at the request body timeout.
	_, _ = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: aigw\r\nContent-Length: 10\r\n\r\n")
	start := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.ReadAll(conn)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("server.request_body_timeout: held for %v", d)
	}
}

func TestSettingOTLPInsecureSkipVerifyIsARelaxation(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	// A collector with a self-signed certificate, which only skipping verification lets aigw export to.
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer sink.Close()
	api, _, logs, stop := startServer(t, settingsConfig(fake, "telemetry: { otlp: { endpoint: \""+sink.URL+"\", tls: { insecure_skip_verify: true } } }\n", ""))
	defer func() { _ = stop() }()
	waitReady(t, "http://"+api, "/readyz")
	if _, _, m := get(t, "http://"+api+"/metrics", ""); !strings.Contains(m, `aigw_config_relaxed_security{aigw_backend="",setting="otlp_insecure_skip_verify"} 1`) {
		t.Error("the OTLP endpoint's skipped verification isn't a relaxation")
	}
	if !strings.Contains(logs.String(), `"setting":"otlp_insecure_skip_verify"`) {
		t.Error("no startup warning")
	}
}
