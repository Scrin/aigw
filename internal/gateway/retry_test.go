package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/testutil"
)

func oneBackend(t *testing.T, o harnessOptions) (*harness, *testutil.Fake) {
	t.Helper()
	fake := testutil.NewFake("m1")
	t.Cleanup(fake.Close)
	return newHarness(t, o, map[string]*testutil.Fake{"alpha": fake}), fake
}

func outcome(h *harness, o string) func() bool {
	return func() bool { return h.metric("aigw_requests_total", map[string]string{"outcome": o}) == 1 }
}

func TestRetriesThenSucceeds(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Status: 503}, testutil.Step{Status: 503})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	readBody(t, resp)
	waitFor(t, "ok", outcome(h, "ok"))
	if n := len(fake.Received()); n != 3 {
		t.Errorf("%d attempts reached the backend", n)
	}
	if v := h.metric("aigw_upstream_retries_total", map[string]string{"reason": "status_503"}); v != 2 {
		t.Errorf("retries %v", v)
	}
	if v := h.metric("aigw_upstream_attempts_total", map[string]string{"outcome": "status_503"}); v != 2 {
		t.Errorf("failed attempts %v", v)
	}
	if v := h.metric("aigw_upstream_retry_backoff_seconds", nil); v != 2 {
		t.Errorf("backoff observations %v", v)
	}
	attempts := h.spansNamed("POST")
	if len(attempts) != 3 {
		t.Fatalf("%d attempt spans", len(attempts))
	}
	resends := map[any]bool{}
	for _, s := range attempts {
		resends[attr(s, "http.request.resend_count")] = true
	}
	if !resends[nil] || !resends[int64(1)] || !resends[int64(2)] {
		t.Errorf("resend counts %v", resends)
	}
	if attr(h.spansNamed("chat m1")[0], "aigw.attempts") != int64(3) {
		t.Error("aigw.attempts")
	}
}

func TestRetriesExhausted(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Status: 503}, testutil.Step{Status: 503}, testutil.Step{Status: 503}, testutil.Step{Status: 503, Body: `{"error":{"message":"still down"}}`})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	body := readBody(t, resp)
	if resp.StatusCode != 503 || !strings.Contains(body, "still down") {
		t.Errorf("the backend's last answer didn't reach the client: %d %s", resp.StatusCode, body)
	}
	waitFor(t, "retries_exhausted", outcome(h, "retries_exhausted"))
	if n := len(fake.Received()); n != 4 {
		t.Errorf("%d attempts, want 4 (3 retries)", n)
	}
	if v := h.metric("aigw_upstream_retries_exhausted_total", nil); v != 1 {
		t.Errorf("exhausted %v", v)
	}
}

func TestNoRetryOn500(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Status: 500})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	readBody(t, resp)
	if resp.StatusCode != 500 || len(fake.Received()) != 1 {
		t.Errorf("%d after %d attempts", resp.StatusCode, len(fake.Received()))
	}
	waitFor(t, "backend_error", outcome(h, "backend_error"))
}

func TestRetryAfterAndRetriesOff(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Status: 429, RetryAfter: "0"})
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 200 {
		t.Errorf("429 then ok: %d", resp.StatusCode)
	}
	waitFor(t, "a 429 retry", func() bool {
		return h.metric("aigw_upstream_retries_total", map[string]string{"reason": "status_429"}) == 1
	})

	h2, fake2 := oneBackend(t, harnessOptions{backendExtra: "    retries: { max: 0 }\n"})
	fake2.Script(testutil.Step{Status: 503})
	if resp := h2.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 503 || len(fake2.Received()) != 1 {
		t.Errorf("retries off: %d after %d attempts", resp.StatusCode, len(fake2.Received()))
	}
}

func TestConnectionLostIsRetried(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Drop: true})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	readBody(t, resp)
	waitFor(t, "ok", outcome(h, "ok"))
	if v := h.metric("aigw_upstream_retries_total", map[string]string{"reason": "connection_lost"}); v != 1 {
		t.Errorf("connection_lost retries %v", v)
	}
}

func TestBackendUnreachable(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{backendExtra: "    retries: { max: 1 }\n"})
	fake.Close()
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "couldn't be reached") {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "retries_exhausted", outcome(h, "retries_exhausted"))
	if v := h.metric("aigw_upstream_retries_total", map[string]string{"reason": "connect"}); v != 1 {
		t.Errorf("connect retries %v", v)
	}
	if v := h.metric("aigw_upstream_attempts_total", map[string]string{"outcome": "connect_error"}); v != 2 {
		t.Errorf("connect_error attempts %v", v)
	}
}

func TestStreamThatBreaksIsNotRetried(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{BreakAfter: 2})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
	data := sseData(readBody(t, resp))
	if resp.StatusCode != 200 || len(data) != 2 {
		t.Errorf("%d, %d events", resp.StatusCode, len(data))
	}
	waitFor(t, "upstream_unreachable", outcome(h, "upstream_unreachable"))
	if n := len(fake.Received()); n != 1 {
		t.Errorf("a stream that had started was retried: %d attempts", n)
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{extra: "timeouts: { stream_idle: 100ms }\n"})
	fake.Script(testutil.Step{StallAfter: 2, StallFor: 3 * time.Second})
	start := time.Now()
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
	readBody(t, resp)
	if time.Since(start) > 2*time.Second {
		t.Error("the idle timeout didn't end the stream")
	}
	waitFor(t, "stream_idle_timeout", outcome(h, "stream_idle_timeout"))
}

func TestRequestTimeout(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{extra: "timeouts: { request: 150ms }\n"})
	fake.Script(testutil.Step{Stall: 3 * time.Second})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusGatewayTimeout {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "timeout", outcome(h, "timeout"))
	if n := len(fake.Received()); n != 1 {
		t.Errorf("a timed-out call was retried: %d", n)
	}
}

func TestClientGoneCancelsTheBackend(t *testing.T) {
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{StallAfter: 2, StallFor: 10 * time.Second})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
	r := bufio.NewReader(resp.Body)
	for range 2 {
		if _, err := r.ReadString('\n'); err != nil && err != io.EOF {
			t.Fatal(err)
		}
	}
	resp.Body.Close()
	waitFor(t, "cancelled", outcome(h, "cancelled"))
	waitFor(t, "the stream gauge to drop", func() bool { return h.metric("aigw_streams_active", nil) == 0 })
}

func TestBodyCutShortIsNoAnswer(t *testing.T) {
	// Not retried: the backend answered, and has usually done (and billed) the work. The client gets aigw's 502, never
	// the truncated body with the backend's 200.
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{CutBody: true})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if body := readBody(t, resp); resp.StatusCode != 502 || !strings.Contains(body, "broke off") {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "upstream_unreachable", outcome(h, "upstream_unreachable"))
	if v := h.metric("aigw_upstream_attempts_total", map[string]string{"outcome": "connection_lost"}); v != 1 {
		t.Errorf("one cut attempt, not retried: %v", v)
	}
	if len(fake.Received()) != 1 {
		t.Errorf("the backend was called %d times", len(fake.Received()))
	}
}

func TestBackendAnswersAigwCantPassOn(t *testing.T) {
	cases := []struct {
		name, outcome, code string
		extra               string
		step                testutil.Step
		words               []string
	}{
		{name: "101 Switching Protocols", outcome: "bad_response", code: "bad_backend_response", step: testutil.Step{Switch: true}},
		{name: "a stream to a request that isn't one", outcome: "bad_response", code: "bad_backend_response", step: testutil.Step{Stream: true}},
		{name: "a body over max_response_body", outcome: "response_too_large", code: "response_too_large", extra: "    max_response_body: 1KiB\n", words: []string{strings.Repeat("x", 4096)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := testutil.NewFake("m1")
			t.Cleanup(fake.Close)
			if c.words != nil {
				fake.Words = c.words
			}
			h := newHarness(t, harnessOptions{backendExtra: "    timeouts: { request: 2s }\n" + c.extra}, map[string]*testutil.Fake{"alpha": fake})
			fake.Script(c.step)
			start := time.Now()
			resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
			body := readBody(t, resp)
			if resp.StatusCode != 502 || !strings.Contains(body, c.code) || time.Since(start) > time.Second {
				t.Errorf("%d after %v: %s", resp.StatusCode, time.Since(start), body)
			}
			waitFor(t, "backend_error", outcome(h, "backend_error"))
			if v := h.metric("aigw_upstream_attempts_total", map[string]string{"outcome": c.outcome}); v != 1 {
				t.Errorf("%s attempts: %v (not retried)", c.outcome, v)
			}
		})
	}
}

func TestNegativeTokenCounts(t *testing.T) {
	// A broken usage report is no usage: the call is answered and recorded, rather than lost to a panic.
	h, fake := oneBackend(t, harnessOptions{})
	fake.Script(testutil.Step{Usage: `{"prompt_tokens":-5,"completion_tokens":2}`})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if body := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(body, `"choices"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	waitFor(t, "ok", outcome(h, "ok"))
	if v := h.metric("aigw_inflight_requests", nil); v != 0 {
		t.Errorf("in flight %v", v)
	}
	if v := h.metric("gen_ai_client_inference_usage_input_tokens_total", nil); v > 0 {
		t.Errorf("a negative count reached the counters: %v", v)
	}
}

func TestReadWholeAfterCancel(t *testing.T) {
	// A clean end of the body while the attempt's context is live is a whole body; after it's done, its cause.
	if b, err := readWhole(context.Background(), strings.NewReader("{}"), 2); err != nil || string(b) != "{}" {
		t.Errorf("live: %q %v", b, err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(api.ErrShutdown)
	if _, err := readWhole(ctx, strings.NewReader("{"), 2); !errors.Is(err, api.ErrShutdown) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := readWhole(context.Background(), strings.NewReader("{}!"), 2); !errors.Is(err, errTooLarge) {
		t.Errorf("over the limit: %v", err)
	}
}

func TestDiscoveryOf101(t *testing.T) {
	// A model list answered 101 is a failed poll at once, not one that waits out the discovery timeout.
	h, fake := oneBackend(t, harnessOptions{backendExtra: "    discovery: { timeout: 5s }\n"})
	fake.SwitchModels(true)
	start := time.Now()
	h.discover()
	if d := time.Since(start); d > time.Second {
		t.Errorf("the poll took %v", d)
	}
	if v := h.metric("aigw_discovery_polls_total", map[string]string{"outcome": "bad_status"}); v != 1 {
		t.Errorf("bad_status polls: %v", v)
	}
}
