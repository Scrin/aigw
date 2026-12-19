package gateway

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/testutil"
)

// The model restrictions' clients' tokens.
const (
	tokenCI   = "aigw_ci"
	tokenOnly = "aigw_only"
	tokenPart = "aigw_part"
)

// restricted is the example the feature was asked for: a backend allowing models A, B and C of the four it lists, and
// a client blocking C and D; then a client with an allowlist, one whose backends are switched by an admin, a
// forwarding backend, and aliases to an allowed and a blocked model.
func restricted(t *testing.T, o harnessOptions) (*harness, *testutil.Fake, *testutil.Fake) {
	t.Helper()
	alpha, fwd := testutil.NewFake("model-a", "model-b", "model-c", "model-d"), testutil.NewFake("listed")
	t.Cleanup(alpha.Close)
	t.Cleanup(fwd.Close)
	o.backendYAML = map[string]string{
		"alpha": "    discovery: { include: [model-a, model-b, model-c] }\n",
		"fwd":   "    discovery: { exclude: [\"*-base\"], unknown_models: forward }\n",
	}
	o.clients = `  - name: ci
    bearer_token_hashes: ["` + auth.HashToken(tokenCI) + `"]
    models: { exclude: [alpha/model-c, alpha/model-d, "fwd/x*"] }
  - name: only
    bearer_token_hashes: ["` + auth.HashToken(tokenOnly) + `"]
    models: { include: [alpha/model-a] }
  - name: part
    bearer_token_hashes: ["` + auth.HashToken(tokenPart) + `"]
    backends: [alpha]
    models: { exclude: [fwd/y] }
`
	o.extra += "aliases:\n  - { name: first, target: alpha/model-a }\n  - { name: third, target: alpha/model-c }\n"
	return newHarness(t, o, map[string]*testutil.Fake{"alpha": alpha, "fwd": fwd}), alpha, fwd
}

// posted is the bodies of the calls a fake received, its discovery polls left out.
func posted(f *testutil.Fake) []string {
	var out []string
	for _, r := range f.Received() {
		if r.Method == http.MethodPost {
			out = append(out, string(r.Raw))
		}
	}
	return out
}

func (h *harness) listIDs(token string) []string {
	h.t.Helper()
	var ids []string
	for _, e := range decode(h.t, readBody(h.t, h.do("GET", "/v1/models", token, "", nil)))["data"].([]any) {
		ids = append(ids, e.(map[string]any)["id"].(string))
	}
	return ids
}

// TestModelRestrictions: a model a restriction leaves out doesn't exist for the client. It isn't listed, looking it up
// or calling it gets what a missing model gets, an alias to it is invisible, and only the reason on the metric, span
// and log line says why.
func TestModelRestrictions(t *testing.T) {
	h, alpha, _ := restricted(t, harnessOptions{})
	if got := h.listIDs(tokenCI); !slices.Equal(got, []string{"first", "alpha/model-a", "alpha/model-b", "fwd/listed"}) {
		t.Errorf("ci's list: %v", got)
	}
	if got := h.listIDs(tokenAgent); !slices.Equal(got, []string{"first", "third", "alpha/model-a", "alpha/model-b", "alpha/model-c", "fwd/listed"}) {
		t.Errorf("an unrestricted client's list: %v", got)
	}
	// C is blocked for the client; D is left out by the backend (and blocked too); E doesn't exist. All three answer
	// alike, with the name they were asked for.
	var bodies []string
	for _, m := range []string{"model-c", "model-d", "model-e"} {
		o := h.observe("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "alpha/"+m, ""))
		if o.status != http.StatusNotFound {
			t.Fatalf("%s: %d %s", m, o.status, o.body)
		}
		bodies = append(bodies, strings.Replace(o.body, m, "X", 1))
		want := map[string]string{"model-c": "model_not_allowed", "model-d": "unknown_model", "model-e": "unknown_model"}[m]
		if o.spans["POST /v1/chat/completions"]["error.type"] != want || o.line["outcome"] != want {
			t.Errorf("%s: error.type %v, outcome %v, want %s", m, o.spans["POST /v1/chat/completions"]["error.type"], o.line["outcome"], want)
		}
		if o.line["model"] != "alpha/"+m {
			t.Errorf("%s: the log line names %v", m, o.line["model"])
		}
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] {
		t.Errorf("a blocked model answers differently from a missing one:\n%s", strings.Join(bodies, "\n"))
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "model_not_allowed", "aigw_client": "ci"}); v != 1 {
		t.Errorf("model_not_allowed rejections: %v", v)
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "unknown_model", "aigw_client": "ci"}); v != 2 {
		t.Errorf("unknown_model rejections: %v", v)
	}
	for _, m := range []string{"alpha/model-c", "alpha/model-e"} {
		if resp := h.do("GET", "/v1/models/"+m, tokenCI, "", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("looking up %s: %d", m, resp.StatusCode)
		}
	}
	if one := decode(t, readBody(t, h.do("GET", "/v1/models/alpha/model-b", tokenCI, "", nil))); one["id"] != "alpha/model-b" {
		t.Errorf("an allowed model's lookup: %v", one)
	}
	// An alias to a blocked model is invisible: it answers as a name no alias has.
	third := h.post("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "third", ""))
	none := h.post("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "fourth", ""))
	if tb, nb := readBody(t, third), readBody(t, none); third.StatusCode != none.StatusCode || strings.Replace(tb, "third", "X", 1) != strings.Replace(nb, "fourth", "X", 1) {
		t.Errorf("an alias to a blocked model shows: %d %s / %d %s", third.StatusCode, tb, none.StatusCode, nb)
	}
	for _, b := range posted(alpha) {
		if strings.Contains(b, "model-c") || strings.Contains(b, "model-d") || strings.Contains(b, "model-e") {
			t.Errorf("a refused model reached the backend: %s", b)
		}
	}
	if resp := h.post("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "first", "")); resp.StatusCode != http.StatusOK {
		t.Errorf("an alias to an allowed model: %d", resp.StatusCode)
	}
}

// TestModelAllowlist: an allowlist covers every backend the client may use.
func TestModelAllowlist(t *testing.T) {
	h, _, fwd := restricted(t, harnessOptions{})
	if got := h.listIDs(tokenOnly); !slices.Equal(got, []string{"first", "alpha/model-a"}) {
		t.Errorf("only's list: %v", got)
	}
	for model, status := range map[string]int{"alpha/model-a": 200, "alpha/model-b": 404, "fwd/listed": 404, "fwd/anything": 404} {
		if resp := h.post("/v1/chat/completions", tokenOnly, fmt.Sprintf(chatBody, model, "")); resp.StatusCode != status {
			t.Errorf("%s: %d, want %d", model, resp.StatusCode, status)
		}
	}
	if len(posted(fwd)) != 0 {
		t.Error("a name the allowlist leaves out was forwarded")
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "model_not_allowed", "aigw_client": "only"}); v != 3 {
		t.Errorf("model_not_allowed rejections: %v", v)
	}
}

// TestForwardedModelRestrictions: a forwarding backend forwards only names its filter lets through, and a client's
// restriction holds for forwarded names too.
func TestForwardedModelRestrictions(t *testing.T) {
	h, _, fwd := restricted(t, harnessOptions{})
	for _, tc := range []struct {
		token, model, reason string
		status               int
	}{
		{tokenAgent, "fwd/anything", "", 200},
		{tokenAgent, "fwd/anything-base", "unknown_model", 404},
		{tokenCI, "fwd/x1", "model_not_allowed", 404},
		{tokenCI, "fwd/y", "", 200},
	} {
		o := h.observe("/v1/chat/completions", tc.token, fmt.Sprintf(chatBody, tc.model, ""))
		if o.status != tc.status {
			t.Errorf("%s: %d, want %d", tc.model, o.status, tc.status)
		}
		if got, _ := o.spans["POST /v1/chat/completions"]["error.type"].(string); tc.reason != "" && got != tc.reason {
			t.Errorf("%s: error.type %q, want %q", tc.model, got, tc.reason)
		}
	}
	forwarded := posted(fwd)
	if len(forwarded) != 2 || strings.Contains(strings.Join(forwarded, ""), "-base") || strings.Contains(strings.Join(forwarded, ""), "x1") {
		t.Errorf("forwarded: %v", forwarded)
	}
}

// TestModelPatternForBackendTakenAway: a pattern for a backend the client may not use stays; the backend's refusal
// comes first, and once an admin gives the backend back the pattern applies again.
func TestModelPatternForBackendTakenAway(t *testing.T) {
	var widened atomic.Bool
	h, _, _ := restricted(t, harnessOptions{clientSet: func(cfg *config.Config) *config.ClientSet {
		clients := slices.Clone(cfg.Clients)
		for i := range clients {
			if clients[i].Name == "part" && widened.Load() {
				clients[i].Backends = []string{"alpha", "fwd"}
			}
		}
		return cfg.NewClientSet(clients, nil, nil)
	}})
	o := h.observe("/v1/chat/completions", tokenPart, fmt.Sprintf(chatBody, "fwd/y", ""))
	if o.status != http.StatusNotFound || o.spans["POST /v1/chat/completions"]["error.type"] != "backend_not_allowed" {
		t.Errorf("before: %d %v", o.status, o.spans["POST /v1/chat/completions"]["error.type"])
	}
	widened.Store(true)
	o = h.observe("/v1/chat/completions", tokenPart, fmt.Sprintf(chatBody, "fwd/y", ""))
	if o.status != http.StatusNotFound || o.spans["POST /v1/chat/completions"]["error.type"] != "model_not_allowed" {
		t.Errorf("after: %d %v", o.status, o.spans["POST /v1/chat/completions"]["error.type"])
	}
	if resp := h.post("/v1/chat/completions", tokenPart, fmt.Sprintf(chatBody, "fwd/z", "")); resp.StatusCode != http.StatusOK {
		t.Errorf("another name on the backend given back: %d", resp.StatusCode)
	}
}

// TestBlockedModelOnColdBackend: before a backend's first poll every name on it gets 503, a blocked one too, so the
// answer can't tell the client the name is on a list.
func TestBlockedModelOnColdBackend(t *testing.T) {
	h, _, _ := restricted(t, harnessOptions{noDiscovery: true})
	blocked := h.post("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "alpha/model-c", ""))
	other := h.post("/v1/chat/completions", tokenCI, fmt.Sprintf(chatBody, "alpha/model-e", ""))
	if blocked.StatusCode != http.StatusServiceUnavailable || other.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("statuses %d %d", blocked.StatusCode, other.StatusCode)
	}
	if b, o := readBody(t, blocked), readBody(t, other); strings.Replace(b, "model-c", "X", 1) != strings.Replace(o, "model-e", "X", 1) {
		t.Errorf("bodies differ:\n%s\n%s", b, o)
	}
}
