package main

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/testutil"
)

func e2eConfig(fake *testutil.Fake, extra string) string {
	return `
server: { listen: "127.0.0.1:0", shutdown_grace: 200ms }
clients: [{ name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }]
metrics: { auth: none }
backends: [{ name: fake, apis: { openai: { base_url: "` + fake.BaseURL() + `" } }, discovery: { interval: 50ms } }]
` + extra
}

func TestServeEndToEnd(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	api, _, logs, stop := startServer(t, e2eConfig(fake, ""))
	base := "http://" + api
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, _, _ := get(t, base+"/readyz", "")
		if code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never ready:\n%s", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer aigw_client")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(resp.Header.Get("X-Trace-Id")) != 32 {
		t.Errorf("chat: %d %v", resp.StatusCode, resp.Header)
	}
	_, _, metrics := get(t, base+"/metrics", "")
	for _, want := range []string{
		`aigw_requests_total{aigw_alias="",aigw_api="openai_chat_completions",aigw_backend="fake",aigw_client="c",outcome="ok"} 1`,
		`aigw_backend_ready{aigw_backend="fake"} 1`, `aigw_ready 1`,
		`gen_ai_client_inference_usage_input_tokens_total{aigw_alias="",aigw_api="openai_chat_completions",aigw_backend="fake",aigw_client="c",gen_ai_operation_name="chat",gen_ai_provider_name="openai",gen_ai_request_model="m1",server_address="127.0.0.1"} 10`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"msg":"backend ready"`) {
		t.Errorf("no backend-ready line:\n%s", logs)
	}
}

func TestShutdownCutsLongRequests(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	fake.Script(testutil.Step{StallAfter: 1, StallFor: 10 * time.Second})
	api, _, logs, stop := startServer(t, e2eConfig(fake, ""))
	base := "http://" + api
	deadline := time.Now().Add(5 * time.Second)
	for code, _, _ := get(t, base+"/readyz", ""); code != 200; code, _, _ = get(t, base+"/readyz", "") {
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","stream":true,"messages":[]}`))
	req.Header.Set("Authorization", "Bearer aigw_client")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 7*time.Second {
		t.Error("the shutdown waited for the stream")
	}
	out := logs.String()
	if !strings.Contains(out, `"msg":"shutdown grace ran out","component":"server","cut_requests":1`) {
		t.Errorf("no cut count:\n%s", out)
	}
	if !strings.Contains(out, `"outcome":"shutdown"`) {
		t.Errorf("the cut request's outcome isn't shutdown:\n%s", out)
	}
}
