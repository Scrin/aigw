package gateway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/testutil"
)

func TestChatNonStream(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": fake})

	resp := h.do("POST", "/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"temperature":0.2`),
		map[string]string{"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00"})
	body := readBody(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	got := decode(t, body)
	if got["model"] != "alpha/m1" {
		t.Errorf("model not rewritten: %v", got["model"])
	}
	if resp.Header.Get("X-Request-Id") != "fake-req-1" || resp.Header.Get("X-Trace-Id") != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("headers: %v", resp.Header)
	}
	last := fake.Last()
	if last.Body["model"] != "m1" || last.Body["temperature"] != 0.2 {
		t.Errorf("the backend got %v", last.Body)
	}
	if last.Header.Get("Authorization") != "" {
		t.Error("the client's credential reached the backend")
	}
	if tp := last.Header.Get("Traceparent"); !strings.HasPrefix(tp, "00-0af7651916cd43dd8448eb211c80319c-") {
		t.Errorf("the client's trace wasn't continued to the backend: %q", tp)
	}

	waitFor(t, "the request to finish", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"outcome": "ok", "aigw_backend": "alpha"}) == 1
	})
	labels := map[string]string{"gen_ai_request_model": "m1", "aigw_client": "agent", "aigw_api": "openai_chat_completions", "gen_ai_provider_name": "openai"}
	if v := h.metric("gen_ai_client_inference_usage_input_tokens_total", labels); v != 10 {
		t.Errorf("input tokens %v", v)
	}
	if v := h.metric("gen_ai_client_inference_usage_output_tokens_total", labels); v != 5 {
		t.Errorf("output tokens %v", v)
	}
	if v := h.metric("gen_ai_client_inference_usage_cache_read_input_tokens_total", labels); v != 4 {
		t.Errorf("cache read tokens %v", v)
	}
	if v := h.metric("gen_ai_client_inference_duration_seconds", labels); v != 1 {
		t.Errorf("duration observations %v", v)
	}
	if v := h.metric("aigw_upstream_attempts_total", map[string]string{"aigw_backend": "alpha", "outcome": "ok"}); v != 1 {
		t.Errorf("attempts %v", v)
	}

	genai := h.spansNamed("chat m1")
	attempts := h.spansNamed("POST")
	servers := h.spansNamed("POST /v1/chat/completions")
	if len(genai) != 1 || len(attempts) != 1 || len(servers) != 1 {
		t.Fatalf("spans: %d genai, %d attempts, %d server", len(genai), len(attempts), len(servers))
	}
	g := genai[0]
	if attempts[0].Parent().SpanID() != g.SpanContext().SpanID() || g.Parent().SpanID() != servers[0].SpanContext().SpanID() {
		t.Error("the spans aren't nested SERVER > GenAI > attempt")
	}
	if !strings.Contains(last.Header.Get("Traceparent"), attempts[0].SpanContext().SpanID().String()) {
		t.Error("the backend's traceparent doesn't name the attempt span")
	}
	for k, want := range map[string]any{
		"gen_ai.operation.name": "chat", "gen_ai.provider.name": "openai", "gen_ai.request.model": "m1",
		"gen_ai.response.model": "m1", "gen_ai.response.id": "chatcmpl-1", "gen_ai.usage.input_tokens": int64(10),
		"gen_ai.usage.output_tokens": int64(5), "gen_ai.request.temperature": 0.2, "openai.api.type": "chat_completions",
		"aigw.backend": "alpha", "aigw.attempts": int64(1),
	} {
		if got := attr(g, k); got != want {
			t.Errorf("GenAI span %s = %v (%T), want %v", k, got, got, want)
		}
	}
	if fr, _ := attr(g, "gen_ai.response.finish_reasons").([]string); len(fr) != 1 || fr[0] != "stop" {
		t.Errorf("finish reasons %v", attr(g, "gen_ai.response.finish_reasons"))
	}
	if attr(servers[0], "aigw.client") != "agent" || attr(servers[0], "aigw.model") != "alpha/m1" {
		t.Error("SERVER span attributes")
	}
	if !strings.Contains(h.logs.String(), `"msg":"request"`) || !strings.Contains(h.logs.String(), `"outcome":"ok"`) {
		t.Errorf("no request line:\n%s", h.logs.String())
	}
}

func TestChatStreamInjectsAndHidesUsage(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": fake})

	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
	body := readBody(t, resp)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	so, _ := fake.Last().Body["stream_options"].(map[string]any)
	if so["include_usage"] != true {
		t.Errorf("include_usage wasn't asked for: %v", fake.Last().Body)
	}
	data := sseData(body)
	if data[len(data)-1] != "[DONE]" {
		t.Errorf("no [DONE]: %v", data)
	}
	var text strings.Builder
	for _, d := range data[:len(data)-1] {
		chunk := decode(t, d)
		if chunk["model"] != "alpha/m1" {
			t.Errorf("chunk model %v", chunk["model"])
		}
		if _, ok := chunk["usage"]; ok {
			t.Errorf("a client that didn't ask got usage: %s", d)
		}
		for _, c := range chunk["choices"].([]any) {
			if delta, ok := c.(map[string]any)["delta"].(map[string]any); ok {
				s, _ := delta["content"].(string)
				text.WriteString(s)
			}
		}
	}
	if text.String() != "Hello!" {
		t.Errorf("content %q", text.String())
	}
	waitFor(t, "the stream to finish", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"outcome": "ok"}) == 1
	})
	for name, want := range map[string]float64{
		"aigw_stream_usage_injected_total": 1, "aigw_stream_usage_dropped_total": 1, "aigw_stream_usage_missing_total": 0,
	} {
		if v := h.metric(name, map[string]string{"aigw_backend": "alpha"}); v != want {
			t.Errorf("%s = %v, want %v", name, v, want)
		}
	}
	if v := h.metric("gen_ai_client_inference_usage_output_tokens_total", map[string]string{"aigw_backend": "alpha"}); v != 3 {
		t.Errorf("output tokens from the injected usage: %v", v)
	}
	if v := h.metric("gen_ai_client_inference_time_to_first_chunk_seconds", map[string]string{"aigw_backend": "alpha"}); v != 1 {
		t.Errorf("time to first chunk observations: %v", v)
	}
	if v := h.metric("gen_ai_client_inference_time_per_output_chunk_seconds", map[string]string{"aigw_backend": "alpha"}); v != 2 {
		t.Errorf("chunk gaps: %v", v)
	}
	if v := h.metric("aigw_stream_events_total", map[string]string{"aigw_backend": "alpha"}); v != float64(len(data)) {
		t.Errorf("events relayed %v, client got %d", v, len(data))
	}
	g := h.spansNamed("chat m1")[0]
	if attr(g, "aigw.chunks") != int64(3) || attr(g, "gen_ai.response.time_to_first_chunk") == nil {
		t.Errorf("stream attributes: chunks %v", attr(g, "aigw.chunks"))
	}
}

func TestChatStreamClientAskedForUsage(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": fake})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true,"stream_options":{"include_usage":true}`))
	data := sseData(readBody(t, resp))
	usageChunk := decode(t, data[len(data)-2])
	if usageChunk["usage"] == nil || len(usageChunk["choices"].([]any)) != 0 {
		t.Errorf("the usage chunk didn't reach a client that asked: %v", usageChunk)
	}
	waitFor(t, "the stream to finish", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"outcome": "ok"}) == 1
	})
	if v := h.metric("aigw_stream_usage_injected_total", nil); v != 0 {
		t.Errorf("injected %v for a client that asked itself", v)
	}
}

func TestChatStreamBackendIgnoresUsage(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	fake.Script(testutil.Step{NoUsage: true})
	h := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": fake})
	readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`)))
	waitFor(t, "usage to be missed", func() bool { return h.metric("aigw_stream_usage_missing_total", nil) == 1 })
}

func TestInjectStreamUsageOff(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{backendExtra: "    inject_stream_usage: false\n"}, map[string]*testutil.Fake{"alpha": fake})
	readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`)))
	if _, ok := fake.Last().Body["stream_options"]; ok {
		t.Errorf("stream_options sent with inject_stream_usage off: %v", fake.Last().Body)
	}
}

func TestRewriteOff(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{extra: "routing: { rewrite_response_model: false, rewrite_owned_by: false }\n"}, map[string]*testutil.Fake{"alpha": fake})
	got := decode(t, readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))))
	if got["model"] != "m1" {
		t.Errorf("model rewritten with the rewrite off: %v", got["model"])
	}
	list := decode(t, readBody(t, h.do("GET", "/v1/models", tokenAgent, "", nil)))
	entry := list["data"].([]any)[0].(map[string]any)
	if entry["id"] != "alpha/m1" || entry["owned_by"] != "library" {
		t.Errorf("model entry %v", entry)
	}
}

func TestInferenceBodiesMustBeJSON(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": fake})
	body := fmt.Sprintf(chatBody, "alpha/m1", "")
	// text/plain and a missing type are what a page on another origin can send without a preflight, an HTML form
	// among them: refused, so CORS keeps other sites from calling aigw through a visitor's browser.
	for ct, want := range map[string]int{
		"application/json": 200, "application/json; charset=utf-8": 200, "Application/JSON": 200,
		"text/plain": 415, "application/x-www-form-urlencoded": 415, "multipart/form-data; boundary=x": 415, "": 415,
	} {
		resp := h.do("POST", "/v1/chat/completions", tokenAgent, body, map[string]string{"Content-Type": ct})
		got := readBody(t, resp)
		if resp.StatusCode != want || (want == 415 && !strings.Contains(got, "Content-Type: application/json")) {
			t.Errorf("%q: %d %s", ct, resp.StatusCode, got)
		}
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "unsupported_media_type"}); v != 4 {
		t.Errorf("rejections %v", v)
	}
}
