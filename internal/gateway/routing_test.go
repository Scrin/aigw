package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/testutil"
)

func twoBackends(t *testing.T, o harnessOptions) (*harness, *testutil.Fake, *testutil.Fake) {
	t.Helper()
	alpha, beta := testutil.NewFake("m1", "org/model"), testutil.NewFake("b1")
	t.Cleanup(alpha.Close)
	t.Cleanup(beta.Close)
	return newHarness(t, o, map[string]*testutil.Fake{"alpha": alpha, "beta": beta}), alpha, beta
}

func TestAuthentication(t *testing.T) {
	h, _, _ := twoBackends(t, harnessOptions{})
	for _, c := range []struct{ token, result string }{{"", "missing"}, {"aigw_wrong", "unknown"}} {
		resp := h.post("/v1/chat/completions", c.token, fmt.Sprintf(chatBody, "alpha/m1", ""))
		body := readBody(t, resp)
		if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `Bearer realm="aigw"`) {
			t.Errorf("%q: %d %v", c.token, resp.StatusCode, resp.Header)
		}
		e := decode(t, body)["error"].(map[string]any)
		if e["type"] != "authentication_error" {
			t.Errorf("error %v", e)
		}
		if v := h.metric("aigw_auth_attempts_total", map[string]string{"realm": "api", "result": c.result}); v != 1 {
			t.Errorf("%s attempts: %v", c.result, v)
		}
	}
	if v := h.metric("aigw_requests_total", nil); v > 0 {
		t.Errorf("a refused request counted as routed: %v", v)
	}
}

func TestRestrictedClientSeesNothingElse(t *testing.T) {
	h, _, beta := twoBackends(t, harnessOptions{})
	refused := h.post("/v1/chat/completions", tokenRestricted, fmt.Sprintf(chatBody, "beta/b1", ""))
	unknown := h.post("/v1/chat/completions", tokenRestricted, fmt.Sprintf(chatBody, "nowhere/b1", ""))
	refusedBody, unknownBody := readBody(t, refused), readBody(t, unknown)
	if refused.StatusCode != 404 || unknown.StatusCode != 404 {
		t.Fatalf("statuses %d %d", refused.StatusCode, unknown.StatusCode)
	}
	if strings.Replace(refusedBody, "beta/b1", "X", 1) != strings.Replace(unknownBody, "nowhere/b1", "X", 1) {
		t.Errorf("a refused backend answers differently from an unknown one:\n%s\n%s", refusedBody, unknownBody)
	}
	for _, k := range []string{"Content-Type", "Www-Authenticate", "Content-Length"} {
		if refused.Header.Get(k) != unknown.Header.Get(k) && k != "Content-Length" {
			t.Errorf("header %s differs", k)
		}
	}
	if len(beta.Received()) != 0 {
		t.Error("a refused request reached the backend")
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "backend_not_allowed", "aigw_client": "restricted"}); v != 1 {
		t.Errorf("backend_not_allowed rejections: %v", v)
	}
	if !strings.Contains(h.logs.String(), `"outcome":"backend_not_allowed"`) {
		t.Error("the log line doesn't record the real reason")
	}
	list := decode(t, readBody(t, h.do("GET", "/v1/models", tokenRestricted, "", nil)))
	for _, e := range list["data"].([]any) {
		if id := e.(map[string]any)["id"].(string); !strings.HasPrefix(id, "alpha/") {
			t.Errorf("a restricted client sees %s", id)
		}
	}
	if resp := h.do("GET", "/v1/models/beta/b1", tokenRestricted, "", nil); resp.StatusCode != 404 {
		t.Errorf("a restricted client can look up another backend's model: %d", resp.StatusCode)
	}
	if resp := h.post("/v1/chat/completions", tokenRestricted, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 200 {
		t.Errorf("an allowed backend: %d", resp.StatusCode)
	}
}

func TestModelList(t *testing.T) {
	h, _, _ := twoBackends(t, harnessOptions{})
	resp := h.do("GET", "/v1/models", tokenAgent, "", nil)
	list := decode(t, readBody(t, resp))
	if list["object"] != "list" {
		t.Errorf("%v", list)
	}
	var ids []string
	for _, e := range list["data"].([]any) {
		m := e.(map[string]any)
		ids = append(ids, m["id"].(string))
		if m["created"] != float64(1700000000) || m["object"] != "model" {
			t.Errorf("entry lost the backend's fields: %v", m)
		}
	}
	if strings.Join(ids, ",") != "alpha/m1,alpha/org/model,beta/b1" {
		t.Errorf("ids %v", ids)
	}
	one := decode(t, readBody(t, h.do("GET", "/v1/models/alpha/org/model", tokenAgent, "", nil)))
	if one["id"] != "alpha/org/model" || one["owned_by"] != "alpha" {
		t.Errorf("one model: %v", one)
	}
	if resp := h.do("GET", "/v1/models/alpha/nope", tokenAgent, "", nil); resp.StatusCode != 404 {
		t.Errorf("unknown model: %d", resp.StatusCode)
	}
}

func TestRoutingErrors(t *testing.T) {
	h, _, _ := twoBackends(t, harnessOptions{})
	cases := []struct {
		body   string
		status int
		reason string
	}{
		{fmt.Sprintf(chatBody, "m1", ""), 400, "bad_model"},
		{fmt.Sprintf(chatBody, "alpha/nope", ""), 404, "unknown_model"},
		{fmt.Sprintf(chatBody, "zeta/m1", ""), 404, "unknown_backend"},
		{`{"messages":[]}`, 400, "bad_request"},
		{`not json`, 400, "bad_request"},
	}
	for _, c := range cases {
		resp := h.post("/v1/chat/completions", tokenAgent, c.body)
		body := readBody(t, resp)
		if resp.StatusCode != c.status {
			t.Errorf("%s: %d %s", c.body, resp.StatusCode, body)
		}
		if _, ok := decode(t, body)["error"]; !ok {
			t.Errorf("%s: no OpenAI error: %s", c.body, body)
		}
	}
	for _, c := range cases {
		if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": c.reason}); v < 1 {
			t.Errorf("%s not counted", c.reason)
		}
	}
	// Backend paths with nested models route on the first '/'.
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/org/model", "")); resp.StatusCode != 200 {
		t.Errorf("nested model: %d", resp.StatusCode)
	}
}

func TestBackendNotYetDiscovered(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{noDiscovery: true}, map[string]*testutil.Fake{"alpha": fake})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if resp.StatusCode != 503 {
		t.Errorf("before discovery: %d", resp.StatusCode)
	}
	readBody(t, resp)
	h.discover()
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 200 {
		t.Errorf("after discovery: %d", resp.StatusCode)
	}
	// A failing poll keeps the last good list routing.
	fake.FailModels(500)
	h.discover()
	if v := h.metric("aigw_backend_up", map[string]string{"aigw_backend": "alpha"}); v != 0 {
		t.Errorf("up after a failed poll: %v", v)
	}
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 200 {
		t.Errorf("routing on the last good list: %d", resp.StatusCode)
	}
	if v := h.metric("aigw_discovery_polls_total", map[string]string{"aigw_backend": "alpha", "outcome": "bad_status"}); v != 1 {
		t.Errorf("bad_status polls: %v", v)
	}
}

func TestDiscoveryFilterAndChanges(t *testing.T) {
	fake := testutil.NewFake("gemma4:e2b", "gemma4:27b", "llama3:8b", "nomic-embed")
	defer fake.Close()
	h := newHarness(t, harnessOptions{backendExtra: "    discovery: { include: ['gemma4:*', 'nomic*'], exclude: ['*27b'] }\n"}, map[string]*testutil.Fake{"alpha": fake})
	st, _ := h.registry.Get("alpha")
	var ids []string
	for _, m := range st.List {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "gemma4:e2b,nomic-embed" {
		t.Errorf("filtered %v", ids)
	}
	fake.SetModels("gemma4:e2b")
	h.discover()
	if v := h.metric("aigw_discovery_model_changes_total", map[string]string{"change": "removed"}); v != 1 {
		t.Errorf("removed %v", v)
	}
	if v := h.metric("aigw_backend_models", map[string]string{"aigw_backend": "alpha"}); v != 1 {
		t.Errorf("models %v", v)
	}
}

func TestStaticListAndForwardUnknown(t *testing.T) {
	fake := testutil.NewFake()
	defer fake.Close()
	h := newHarness(t, harnessOptions{noDiscovery: true, backendExtra: "    discovery: { enabled: false, models: [m1], unknown_models: forward }\n"},
		map[string]*testutil.Fake{"alpha": fake})
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 200 {
		t.Errorf("a static model before any poll: %d", resp.StatusCode)
	}
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/unlisted", "")); resp.StatusCode != 200 {
		t.Errorf("a forwarded model: %d", resp.StatusCode)
	}
	if fake.Last().Body["model"] != "unlisted" {
		t.Errorf("forwarded as %v", fake.Last().Body["model"])
	}
	waitFor(t, "both requests", func() bool { return h.metric("aigw_requests_total", map[string]string{"outcome": "ok"}) == 2 })
	if v := h.metric("gen_ai_client_inference_duration_seconds", map[string]string{"gen_ai_request_model": "other"}); v != 1 {
		t.Errorf("a forwarded model isn't labelled other: %v", v)
	}
	if g := h.spansNamed("chat unlisted"); len(g) != 1 {
		t.Error("the span lost the real model name")
	}
}

func TestDefaultBackend(t *testing.T) {
	h, _, beta := twoBackends(t, harnessOptions{extra: "routing: { default_backend: beta }\n"})
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "b1", "")); resp.StatusCode != 200 {
		t.Fatalf("unprefixed: %d", resp.StatusCode)
	}
	if beta.Last().Body["model"] != "b1" {
		t.Errorf("%v", beta.Last().Body)
	}
}

func TestBodyTooLarge(t *testing.T) {
	h, alpha, _ := twoBackends(t, harnessOptions{extra: "server: { max_request_body: 100 }\n"})
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"pad":"`+strings.Repeat("x", 200)+`"`))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("%d", resp.StatusCode)
	}
	readBody(t, resp)
	if len(alpha.Received()) != 0 {
		t.Error("an oversized request reached the backend")
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "body_too_large"}); v != 1 {
		t.Errorf("%v", v)
	}
}

func TestAnonymousAccess(t *testing.T) {
	h, _, beta := twoBackends(t, harnessOptions{
		clients: "  - name: guest\n    backends: [beta]\n",
		extra:   "auth: { anonymous: { client: guest } }\n",
	})
	if resp := h.post("/v1/chat/completions", "", fmt.Sprintf(chatBody, "beta/b1", "")); resp.StatusCode != 200 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	if len(beta.Received()) != 1 {
		t.Error("the anonymous request didn't reach the backend")
	}
	if resp := h.post("/v1/chat/completions", "", fmt.Sprintf(chatBody, "alpha/m1", "")); resp.StatusCode != 404 {
		t.Errorf("the anonymous client's restriction: %d", resp.StatusCode)
	}
	if resp := h.post("/v1/chat/completions", "aigw_wrong", fmt.Sprintf(chatBody, "beta/b1", "")); resp.StatusCode != 401 {
		t.Errorf("a wrong credential fell back to anonymous: %d", resp.StatusCode)
	}
	waitFor(t, "the anonymous request", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"aigw_client": "guest", "outcome": "ok"}) == 1
	})
	if v := h.metric("aigw_auth_attempts_total", map[string]string{"result": "anonymous"}); v != 2 {
		t.Errorf("anonymous attempts: %v", v)
	}
}

func TestHeaders(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{
		extra:        "headers: { forward_to_backend: [X-Tenant], forward_to_client: [X-Shared] }\n",
		backendExtra: "    headers: { forward_to_client: [X-Request-Id], set: { X-Deployment: { value_env: DEPLOYMENT } } }\n    auth: { bearer: { token_env: BACKEND_TOKEN } }\n",
		env:          map[string]string{"DEPLOYMENT": "blue", "BACKEND_TOKEN": "s3cret"},
	}, map[string]*testutil.Fake{"alpha": fake})
	resp := h.do("POST", "/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""), map[string]string{
		"X-Tenant": "t1", "X-Other": "no", "User-Agent": "test-agent", "X-Request-Id": "r1", "Cookie": "c=1",
	})
	readBody(t, resp)
	got := fake.Last().Header
	for k, want := range map[string]string{
		"X-Tenant": "t1", "User-Agent": "test-agent", "X-Request-Id": "r1", "X-Deployment": "blue",
		"Authorization": "Bearer s3cret", "X-Other": "", "Cookie": "",
	} {
		if got.Get(k) != want {
			t.Errorf("backend got %s = %q, want %q", k, got.Get(k), want)
		}
	}
	if resp.Header.Get("X-Request-Id") != "fake-req-1" {
		t.Errorf("response headers %v", resp.Header)
	}
	if strings.Contains(h.logs.String(), "s3cret") || strings.Contains(h.logs.String(), "blue\"") {
		t.Error("a secret reached the log")
	}
}
