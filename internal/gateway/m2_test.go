package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/testutil"
)

func TestEmbeddings(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.SetModels("e1")
	h.discover()
	resp := h.do("POST", "/v1/embeddings", tokenAgent, `{"model":"alpha/e1","input":"hello","encoding_format":"float"}`, nil)
	got := decode(t, readBody(t, resp))
	if resp.StatusCode != 200 || got["model"] != "alpha/e1" {
		t.Fatalf("%d %v", resp.StatusCode, got)
	}
	if fake.Last().Path != "/v1/embeddings" || fake.Last().Body["model"] != "e1" {
		t.Errorf("backend got %s %v", fake.Last().Path, fake.Last().Body)
	}
	waitFor(t, "ok", outcome(h, "ok"))
	labels := map[string]string{"gen_ai_operation_name": "embeddings", "aigw_api": "openai_embeddings"}
	if v := h.metric("gen_ai_client_embeddings_duration_seconds", labels); v != 1 {
		t.Errorf("embeddings duration %v", v)
	}
	if v := testutil.HistogramSum(h.metrics.Registry(), "gen_ai_client_embeddings_operation_input_tokens", labels); v != 3 {
		t.Errorf("embeddings input tokens %v", v)
	}
	if v := h.metric("gen_ai_client_inference_duration_seconds", nil); v > 0 {
		t.Errorf("an embeddings call counted as inference: %v", v)
	}
	s := h.spansNamed("embeddings e1")
	if len(s) != 1 || attr(s[0], "openai.api.type") != nil {
		t.Errorf("embeddings span: %d", len(s))
	} else if fmts, _ := attr(s[0], "gen_ai.request.encoding_formats").([]string); len(fmts) != 1 || fmts[0] != "float" {
		t.Errorf("encoding formats %v", attr(s[0], "gen_ai.request.encoding_formats"))
	}
}

func TestResponses(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	resp := h.do("POST", "/v1/responses", tokenAgent, `{"model":"alpha/m1","input":"hi","max_output_tokens":20}`, nil)
	got := decode(t, readBody(t, resp))
	if resp.StatusCode != 200 || got["model"] != "alpha/m1" || fake.Last().Path != "/v1/responses" {
		t.Fatalf("%d %v %s", resp.StatusCode, got, fake.Last().Path)
	}
	resp = h.do("POST", "/v1/responses", tokenAgent, `{"model":"alpha/m1","input":"hi","stream":true}`, nil)
	stream := readBody(t, resp)
	if _, ok := fake.Last().Body["stream_options"]; ok {
		t.Error("stream_options sent to the Responses API")
	}
	for _, want := range []string{"event: response.created", "event: response.output_text.delta", "event: response.completed", `"model":"alpha/m1"`} {
		if !strings.Contains(stream, want) {
			t.Errorf("stream lacks %s:\n%s", want, stream)
		}
	}
	waitFor(t, "both", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"aigw_api": "openai_responses", "outcome": "ok"}) == 2
	})
	labels := map[string]string{"aigw_api": "openai_responses"}
	if v := h.metric("gen_ai_client_inference_usage_input_tokens_total", labels); v != 16 {
		t.Errorf("input tokens %v", v)
	}
	if v := h.metric("gen_ai_client_inference_usage_reasoning_output_tokens_total", labels); v != 2 {
		t.Errorf("reasoning tokens %v", v)
	}
	if v := h.metric("aigw_stream_usage_missing_total", nil); v != 0 {
		t.Errorf("usage missing %v", v)
	}
	if v := h.metric("gen_ai_client_inference_time_to_first_chunk_seconds", labels); v != 1 {
		t.Errorf("time to first chunk %v", v)
	}
	for _, s := range h.spansNamed("chat m1") {
		if attr(s, "openai.api.type") != "responses" {
			t.Errorf("openai.api.type %v", attr(s, "openai.api.type"))
		}
	}
}

func TestResponsesSubResourcesAreUnsupported(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/responses/resp_1"},
		{"DELETE", "/v1/responses/resp_1"},
		{"POST", "/v1/responses/resp_1/cancel"},
		{"GET", "/v1/responses/resp_1/input_items"},
	} {
		resp := h.do(c.method, c.path, tokenAgent, "", nil)
		body := readBody(t, resp)
		if resp.StatusCode != 404 || !strings.Contains(body, "stored responses") {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	if resp := h.do("GET", "/v1/responses/resp_1", "", "", nil); resp.StatusCode != 401 {
		t.Errorf("unauthenticated: %d", resp.StatusCode)
	}
	if len(fake.Received()) != 0 {
		t.Error("an unsupported request reached the backend")
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "unsupported_endpoint", "aigw_api": "openai_responses"}); v != 4 {
		t.Errorf("unsupported_endpoint %v", v)
	}
}

const toolsBody = `{"model":"%s","store":false,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"%s"}],
	"tools":[{"type":"function","function":{"name":"look","parameters":{"type":"object"}}}]%s}`

// spanMessages reads a content attribute of the last chat m1 span.
func spanMessages(t *testing.T, h *harness, key string) []map[string]any {
	t.Helper()
	spans := h.spansNamed("chat m1")
	if len(spans) == 0 {
		t.Fatal("no GenAI span")
	}
	v, ok := attr(spans[len(spans)-1], key).(string)
	if !ok {
		return nil
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		t.Fatalf("%s isn't JSON: %v\n%s", key, err, v)
	}
	return out
}

func TestCapturePrecedence(t *testing.T) {
	cases := []struct {
		name          string
		opts          harnessOptions
		token         string
		spans, events bool
	}{
		{"off by default", harnessOptions{logs: true}, tokenAgent, false, false},
		{"global spans", harnessOptions{logs: true, capture: config.SpanOnly}, tokenAgent, true, false},
		{"backend events", harnessOptions{logs: true, backendExtra: "    capture_content: EVENT_ONLY\n"}, tokenAgent, false, true},
		{"client wins over backend", harnessOptions{
			logs: true, backendExtra: "    capture_content: SPAN_AND_EVENT\n",
			clients: "  - name: quiet\n    bearer_token_hashes: [\"" + hashOf("aigw_quiet") + "\"]\n    capture_content: NO_CONTENT\n",
		}, "aigw_quiet", false, false},
		{"client turns it on", harnessOptions{
			logs:    true,
			clients: "  - name: loud\n    bearer_token_hashes: [\"" + hashOf("aigw_loud") + "\"]\n    capture_content: SPAN_AND_EVENT\n",
		}, "aigw_loud", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _ := oneBackend(t, c.opts)
			resp := h.post("/v1/chat/completions", c.token, fmt.Sprintf(toolsBody, "alpha/m1", "what is it?", ""))
			readBody(t, resp)
			if resp.StatusCode != 200 {
				t.Fatalf("%d", resp.StatusCode)
			}
			waitFor(t, "ok", outcome(h, "ok"))
			in := spanMessages(t, h, "gen_ai.input.messages")
			if (in != nil) != c.spans {
				t.Errorf("span content %v, want %v", in != nil, c.spans)
			}
			if c.spans {
				out := spanMessages(t, h, "gen_ai.output.messages")
				if len(in) != 2 || in[1]["parts"].([]any)[0].(map[string]any)["content"] != "what is it?" || len(out) != 1 {
					t.Errorf("in %v out %v", in, out)
				}
				if tools := spanMessages(t, h, "gen_ai.tool.definitions"); len(tools) != 1 {
					t.Errorf("tool definitions %v", tools)
				}
				if v := h.metric("aigw_content_captured_total", map[string]string{"signal": "span"}); v != 1 {
					t.Errorf("captured %v", v)
				}
			}
			details := h.events.named(eventDetails)
			if (len(details) == 1) != c.events {
				t.Fatalf("%d details events, want events %v", len(details), c.events)
			}
			if c.events {
				v, ok := recordAttr(details[0], "gen_ai.input.messages")
				if !ok || v.Type() != attribute.SLICE {
					t.Errorf("event content isn't structured: %v %v", ok, v.Type())
				}
				if v, _ := recordAttr(details[0], "gen_ai.request.model"); v.AsString() != "m1" {
					t.Errorf("event model %v", v.AsString())
				}
				if v, _ := recordAttr(details[0], "event.name"); v.AsString() != eventDetails {
					t.Errorf("event.name attribute %q", v.AsString())
				}
				if details[0].TraceID() != h.spansNamed("chat m1")[0].SpanContext().TraceID() {
					t.Error("the event isn't correlated with the GenAI span")
				}
				if n := h.metric("aigw_genai_events_total", map[string]string{"event": "operation_details"}); n != 1 {
					t.Errorf("events %v", n)
				}
			}
		})
	}
}

func hashOf(token string) string { return auth.HashToken(token) }

func TestCaptureStreamAndCap(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{capture: config.SpanOnly, extra: "telemetry: { capture_content_max_bytes: 300 }\n"})
	fake.Words = []string{"one ", "two ", "three"}
	long := strings.Repeat("abcdefghij", 100)
	readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(toolsBody, "alpha/m1", long, `,"stream":true`)))
	waitFor(t, "ok", outcome(h, "ok"))
	out := spanMessages(t, h, "gen_ai.output.messages")
	if len(out) != 1 || out[0]["parts"].([]any)[0].(map[string]any)["content"] != "one two three" {
		t.Errorf("stream output not assembled: %v", out)
	}
	s := h.spansNamed("chat m1")[0]
	in, _ := attr(s, "gen_ai.input.messages").(string)
	if len(in) > 300 || attr(s, "aigw.content.truncated") != true || !json.Valid([]byte(in)) {
		t.Errorf("cap: %d bytes, truncated %v, valid %v", len(in), attr(s, "aigw.content.truncated"), json.Valid([]byte(in)))
	}
	if v := h.metric("aigw_content_truncated_total", map[string]string{"signal": "span"}); v != 1 {
		t.Errorf("truncated %v", v)
	}
}

func TestDetailsAlwaysAndExceptions(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{logs: true, extra: "telemetry: { logs: { details_events: always } }\n"})
	readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")))
	waitFor(t, "ok", outcome(h, "ok"))
	details := h.events.named(eventDetails)
	if len(details) != 1 {
		t.Fatalf("%d details events", len(details))
	}
	if _, ok := recordAttr(details[0], "gen_ai.input.messages"); ok {
		t.Error("a details event carried content with capture off")
	}
	fake.Script(testutil.Step{Status: 500})
	readBody(t, h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")))
	waitFor(t, "backend_error", outcome(h, "backend_error"))
	exc := h.events.named(eventException)
	if len(exc) != 1 {
		t.Fatalf("%d exception events", len(exc))
	}
	if v, _ := recordAttr(exc[0], "event.name"); v.AsString() != eventException || exc[0].EventName() != eventException {
		t.Errorf("exception event name: field %q, attribute %q", exc[0].EventName(), v.AsString())
	}
	if v, _ := recordAttr(exc[0], "exception.type"); v.AsString() != "500" {
		t.Errorf("exception.type %v", v.AsString())
	}
	if exc[0].Severity().String() != "WARN" {
		t.Errorf("severity %v", exc[0].Severity())
	}
}
