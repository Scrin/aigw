package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/testutil"
)

const tokenHidden = "aigw_hidden"

// costHarness has a backend priced in euros (alpha: m1 and e1 priced, m2 not) and one without prices (beta, in
// dollars), an alias to alpha/m1, and a client that doesn't see costs.
func costHarness(t *testing.T, extra string) (h *harness, eu, us *testutil.Fake) {
	t.Helper()
	eu, us = testutil.NewFake("m1", "m2", "e1"), testutil.NewFake("m1")
	t.Cleanup(eu.Close)
	t.Cleanup(us.Close)
	us.SetModelFields(`"pricing":{"prompt":"0.000001","completion":"0.000002"}`)
	h = newHarness(t, harnessOptions{
		logs:    true,
		clients: "  - name: hidden\n    bearer_token_hashes: [\"" + auth.HashToken(tokenHidden) + "\"]\n    costs: { responses: false }\n",
		backendYAML: map[string]string{"alpha": `    costs:
      currency: EUR
      prices:
        - { model: m1, input: 1, output: 2, request: 0.001 }
        - { model: e1, input: 0.02 }
`},
		extra: "aliases: [{ name: chat, target: alpha/m1 }]\ntelemetry: { logs: { details_events: always } }\n" + extra,
	}, map[string]*testutil.Fake{"alpha": eu, "beta": us})
	return h, eu, us
}

// delta sums what a request added to a metric's series whose labels include the given ones (a histogram's count).
func delta(o observed, name string, labels map[string]string) float64 {
	total := 0.0
	for key, v := range o.metrics {
		metric, rest, _ := strings.Cut(key, "{")
		set, suffix, _ := strings.Cut(rest, "}")
		if metric != name || (suffix != "" && suffix != "#count") {
			continue
		}
		have := map[string]string{}
		for kv := range strings.SplitSeq(set, ",") {
			k, val, _ := strings.Cut(kv, "=")
			have[k] = val
		}
		match := true
		for k, want := range labels {
			if have[k] != want {
				match = false
			}
		}
		if match {
			total += v
		}
	}
	return total
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

// num reads a decoded JSON number or float attribute; anything else is NaN, which is near nothing.
func num(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return math.NaN()
}

// usageIn decodes the usage object of a response body.
func usageIn(t *testing.T, body string) map[string]any {
	t.Helper()
	var m struct {
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	return m.Usage
}

func TestCostDecisions(t *testing.T) {
	h, eu, us := costHarness(t, "")
	genai := "chat m1"
	// alpha/m1 at 1 and 2 per million and 0.001 a call. The fake reports 10 input tokens (4 cached, priced as input) and
	// 5 output tokens: 10 × 1 + 5 × 2 = 20 millionths, plus the fee.
	const m1Cost = 0.00102
	cases := []struct {
		name, model string
		step        testutil.Step
		backend     *testutil.Fake
		decision    string
		cost        float64 // 0 with known false
		known       bool
		currency    string
		source      string
		check       func(t *testing.T, u map[string]any, spanAttrs map[string]any)
	}{
		{
			name: "a configured price", model: "alpha/m1", backend: eu, decision: "local", cost: m1Cost, known: true, currency: "EUR", source: "local",
			check: func(t *testing.T, u, s map[string]any) {
				if u["is_byok"] != false || s["aigw.cost.output"] != 10e-6 || s["aigw.cost.request"] != 0.001 {
					t.Errorf("usage %v, span %v", u, s)
				}
			},
		},
		{
			name: "a configured price over the backend's", model: "alpha/m1", backend: eu, decision: "local_over_provider", cost: m1Cost, known: true, currency: "EUR", source: "local",
			step: testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.5,"is_byok":true,"cost_details":{"upstream_inference_cost":1}}`},
			check: func(t *testing.T, u, _ map[string]any) {
				if u["is_byok"] != false || u["cost_details"] != nil {
					t.Errorf("the backend's BYOK fields must go, so clients show aigw's figure: %v", u)
				}
			},
		},
		{
			name: "the backend's own cost", model: "alpha/m2", backend: eu, decision: "provider", cost: 0.25, known: true, currency: "EUR", source: "provider",
			step: testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.25}`},
		},
		{
			name: "a BYOK call through the backend", model: "beta/m1", backend: us, decision: "provider", cost: 0.21, known: true, currency: "USD", source: "provider",
			step: testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.01,"is_byok":true,"cost_details":{"upstream_inference_cost":0.2}}`},
			check: func(t *testing.T, u, s map[string]any) {
				if u["cost"] != 0.01 || u["is_byok"] != true || u["cost_details"] == nil || s["aigw.cost.upstream"] != 0.2 {
					t.Errorf("the response passes through unchanged, the span has the upstream part: usage %v, span %v", u, s)
				}
			},
		},
		{name: "no price and no reported cost", model: "beta/m1", backend: us, decision: "no_price", currency: "USD"},
		{
			name: "a malformed reported cost", model: "beta/m1", backend: us, decision: "bad_provider_cost", currency: "USD",
			step: testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":"x"}`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.backend.Script(c.step)
			o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, c.model, ""))
			u := usageIn(t, o.body)
			span := o.spans[strings.Replace(genai, "m1", strings.SplitN(c.model, "/", 2)[1], 1)]
			if v := delta(o, "aigw_cost_decisions_total", map[string]string{"decision": c.decision}); v != 1 {
				t.Errorf("decision %s counted %v times", c.decision, v)
			}
			if !c.known {
				if _, ok := u["cost"]; ok {
					t.Errorf("an unknown cost isn't in the response: %v", u)
				}
				if span["aigw.cost.missing"] != c.decision || o.line["cost_missing"] != c.decision {
					t.Errorf("why it's missing: span %v, log %v", span["aigw.cost.missing"], o.line["cost_missing"])
				}
				if v := delta(o, "aigw_cost_total", nil); v != 0 {
					t.Errorf("an unknown cost adds no spend: %v", v)
				}
				return
			}
			if c.source == "local" && !near(num(u["cost"]), c.cost) {
				t.Errorf("response cost %v, want %v", u["cost"], c.cost)
			}
			if u["cost_currency"] != c.currency {
				t.Errorf("response currency %v, want %s", u["cost_currency"], c.currency)
			}
			if !near(num(span["aigw.cost.amount"]), c.cost) || span["aigw.cost.currency"] != c.currency || span["aigw.cost.source"] != c.source {
				t.Errorf("span: %v %v %v", span["aigw.cost.amount"], span["aigw.cost.currency"], span["aigw.cost.source"])
			}
			if !near(num(o.line["cost"]), c.cost) || o.line["cost_currency"] != c.currency || o.line["cost_source"] != c.source {
				t.Errorf("log line: %v %v %v", o.line["cost"], o.line["cost_currency"], o.line["cost_source"])
			}
			spend := 0.0
			for key, v := range o.metrics {
				if strings.HasPrefix(key, "aigw_cost_total{") && strings.Contains(key, "currency="+c.currency) && strings.Contains(key, "source="+c.source) {
					spend += v
				}
			}
			if !near(spend, c.cost) || delta(o, "aigw_operation_cost", map[string]string{"currency": c.currency}) != 1 {
				t.Errorf("metrics: spend %v, want %v", spend, c.cost)
			}
			if ev := o.events["gen_ai.client.inference.operation.details"]; !near(num(ev["aigw.cost.amount"]), c.cost) {
				t.Errorf("event: %v", ev)
			}
			if c.check != nil {
				c.check(t, u, span)
			}
		})
	}
	t.Run("a price without usage", func(t *testing.T) {
		eu.Script(testutil.Step{NoUsage: true})
		o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
		if delta(o, "aigw_cost_decisions_total", map[string]string{"decision": "no_usage"}) != 1 || o.spans["chat m1"]["aigw.cost.missing"] != "no_usage" {
			t.Errorf("no_usage: %v", o.spans["chat m1"])
		}
	})
	t.Run("counts that don't add up", func(t *testing.T) {
		eu.Script(testutil.Step{Usage: `{"prompt_tokens":2,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":4}}`})
		o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
		if delta(o, "aigw_cost_clamped_total", map[string]string{"aigw_backend": "alpha"}) != 1 {
			t.Error("clamping isn't counted")
		}
	})
}

// TestFailedCallsAreNotWithoutUsage: a call that fails before its usage is call_failed, with a price or without one, so
// no_usage counts only calls that succeeded and an alert on it needs no correction for failures.
func TestFailedCallsAreNotWithoutUsage(t *testing.T) {
	h, eu, us := costHarness(t, "")
	for _, c := range []struct {
		name, model, extra string
		step               testutil.Step
		backend            *testutil.Fake
	}{
		{"an error status", "alpha/m1", "", testutil.Step{Status: 400}, eu},
		{"a body cut short", "alpha/m1", "", testutil.Step{CutBody: true}, eu},
		{"a stream broken off", "alpha/m1", `,"stream":true`, testutil.Step{BreakAfter: 1}, eu},
		{"no price either", "beta/m1", "", testutil.Step{Status: 400}, us},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.backend.Script(c.step)
			o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, c.model, c.extra))
			if v := delta(o, "aigw_cost_decisions_total", map[string]string{"decision": "call_failed"}); v != 1 {
				t.Errorf("call_failed counted %v times", v)
			}
			if v := delta(o, "aigw_cost_decisions_total", nil); v != 1 {
				t.Errorf("%v decisions for one call", v)
			}
			if o.spans["chat m1"]["aigw.cost.missing"] != "call_failed" || o.line["cost_missing"] != "call_failed" {
				t.Errorf("why it's missing: span %v, log %v", o.spans["chat m1"]["aigw.cost.missing"], o.line["cost_missing"])
			}
		})
	}
}

// TestNoUsageStartsAtZero: a discovered model with a price has its no_usage series before its first call, so increase()
// sees the first call without usage. A model without a price can't have one, and gets no series.
func TestNoUsageStartsAtZero(t *testing.T) {
	h, _, _ := costHarness(t, "")
	value := func(backendName, model, decision string) float64 {
		return testutil.MetricValue(h.metrics.Registry(), "aigw_cost_decisions_total", map[string]string{
			"aigw_backend": backendName, "gen_ai_request_model": model, "decision": decision,
		})
	}
	if v := value("alpha", "m1", "no_usage"); v != 0 {
		t.Errorf("a priced model's no_usage: %v, want 0 (present)", v)
	}
	if v := value("alpha", "m2", "no_usage"); v >= 0 {
		t.Errorf("a model without a price has a no_usage series: %v", v)
	}
	if v := value("beta", "m1", "no_usage"); v >= 0 {
		t.Errorf("a backend without prices has a no_usage series: %v", v)
	}
}

func TestCostThroughEveryAPI(t *testing.T) {
	h, _, _ := costHarness(t, "")
	// An alias costs what its target does, in the same currency.
	direct := usageIn(t, h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")).body)
	aliased := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "chat", ""))
	if u := usageIn(t, aliased.body); u["cost"] != direct["cost"] || u["cost_currency"] != "EUR" {
		t.Errorf("alias %v, direct %v", u, direct)
	}
	if delta(aliased, "aigw_cost_total", map[string]string{"aigw_alias": "chat", "gen_ai_request_model": "m1"}) == 0 {
		t.Error("the alias's spend is under the real model, with the alias")
	}

	// Streams: the usage chunk carries the cost when the client asked, by OpenAI's flag or OpenRouter's.
	for _, ask := range []string{`,"stream_options":{"include_usage":true}`, `,"usage":{"include":true}`} {
		resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`+ask))
		events := sseData(readBody(t, resp))
		found := false
		for _, d := range events {
			if strings.Contains(d, `"usage":{`) {
				// The stream reports 10 input and 3 output tokens: 10 × 1 + 3 × 2 millionths, plus the fee.
				u := usageIn(t, d)
				found = u["cost"] != nil && near(num(u["cost"]), 0.001016)
				if u["cost_currency"] != "EUR" {
					t.Errorf("%s: usage chunk %s", ask, d)
				}
			}
		}
		if !found {
			t.Errorf("%s: no usage chunk with a cost in %v", ask, events)
		}
	}
	// A client that didn't ask gets no usage chunk, but the cost is still recorded.
	o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", `,"stream":true`))
	if strings.Contains(o.body, `"usage":{`) || o.spans["chat m1"]["aigw.cost.amount"] == nil {
		t.Errorf("unasked: body has usage %v, span cost %v", strings.Contains(o.body, `"usage":{`), o.spans["chat m1"]["aigw.cost.amount"])
	}

	// The Responses API: 8 input, 3 output of which 1 reasoning (priced as output): 8 + 3 × 2 millionths + the fee.
	resp := h.post("/v1/responses", tokenAgent, `{"model":"alpha/m1","input":"hi"}`)
	if u := usageIn(t, readBody(t, resp)); !near(num(u["cost"]), 0.001014) || u["cost_currency"] != "EUR" {
		t.Errorf("responses: %v", u)
	}
	resp = h.post("/v1/responses", tokenAgent, `{"model":"alpha/m1","input":"hi","stream":true}`)
	completed := false
	for _, d := range sseData(readBody(t, resp)) {
		if strings.Contains(d, `"response.completed"`) {
			completed = strings.Contains(d, `"cost":0.001014`) && strings.Contains(d, `"cost_currency":"EUR"`)
		}
	}
	if !completed {
		t.Error("the response.completed event lacks the cost")
	}
	// Embeddings: 3 input tokens at 0.02 per million.
	resp = h.post("/v1/embeddings", tokenAgent, `{"model":"alpha/e1","input":"hi"}`)
	if body := readBody(t, resp); !strings.Contains(body, `"cost":0.00000006`) {
		t.Errorf("embeddings, written as a plain decimal: %s", body)
	}
}

func TestCostsHiddenAndOff(t *testing.T) {
	h, _, us := costHarness(t, "")
	// A client that doesn't see costs gets none in its responses, the backend's included; they're recorded anyway.
	us.Script(testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.01,"is_byok":false}`})
	o := h.observe("/v1/chat/completions", tokenHidden, fmt.Sprintf(chatBody, "beta/m1", ""))
	u := usageIn(t, o.body)
	for _, k := range []string{"cost", "cost_currency", "is_byok", "cost_details"} {
		if _, ok := u[k]; ok {
			t.Errorf("hidden client got %s: %v", k, u)
		}
	}
	if o.spans["chat m1"]["aigw.cost.amount"] != 0.01 || o.line["cost"] != 0.01 {
		t.Errorf("still recorded: span %v, log %v", o.spans["chat m1"]["aigw.cost.amount"], o.line["cost"])
	}

	// With costs off, aigw adds and records nothing, and the backend's own fields pass through untouched.
	off, _, usOff := costHarness(t, "costs: { enabled: false }\n")
	usOff.Script(testutil.Step{Usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.01}`})
	o = off.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "beta/m1", ""))
	if u := usageIn(t, o.body); u["cost"] != 0.01 || u["cost_currency"] != nil {
		t.Errorf("off, the backend's cost passes untouched: %v", u)
	}
	o = off.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if u := usageIn(t, o.body); u["cost"] != nil {
		t.Errorf("off, no cost is added: %v", u)
	}
	for k := range o.spans["chat m1"] {
		if strings.HasPrefix(k, "aigw.cost.") {
			t.Errorf("off, the span has %s", k)
		}
	}
	if _, ok := o.line["cost_missing"]; ok || delta(o, "aigw_cost_decisions_total", nil) != 0 {
		t.Errorf("off, nothing is recorded: log %v", o.line)
	}
}

func TestPricingInModelList(t *testing.T) {
	h, _, _ := costHarness(t, "")
	list := func(token string) map[string]map[string]any {
		resp := h.do(http.MethodGet, "/v1/models", token, "", nil)
		var l struct {
			Data []struct {
				ID      string         `json:"id"`
				Pricing map[string]any `json:"pricing"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(readBody(t, resp)), &l); err != nil {
			t.Fatal(err)
		}
		out := map[string]map[string]any{}
		for _, m := range l.Data {
			out[m.ID] = m.Pricing
		}
		return out
	}
	got := list(tokenAgent)
	want := map[string]any{
		"prompt": "0.000001", "completion": "0.000002", "input_cache_read": "0.000001", "input_cache_write": "0.000001",
		"internal_reasoning": "0.000002", "request": "0.001", "currency": "EUR",
	}
	for _, id := range []string{"alpha/m1", "chat"} {
		if fmt.Sprint(got[id]) != fmt.Sprint(want) {
			t.Errorf("%s pricing:\n got  %v\n want %v", id, got[id], want)
		}
	}
	if got["alpha/m2"] != nil {
		t.Errorf("an unpriced model has no pricing: %v", got["alpha/m2"])
	}
	if got["beta/m1"]["prompt"] != "0.000001" || got["beta/m1"]["currency"] != nil {
		t.Errorf("a backend's own pricing passes through: %v", got["beta/m1"])
	}
	for id, p := range list(tokenHidden) {
		if p != nil {
			t.Errorf("a client that doesn't see costs got pricing for %s: %v", id, p)
		}
	}
	resp := h.do(http.MethodGet, "/v1/models/chat", tokenAgent, "", nil)
	if m := decode(t, readBody(t, resp)); m["pricing"] == nil {
		t.Errorf("showing one model: %v", m)
	}
}

// TestCostAsClientsReadIt decodes responses the way Cline and Kilo Code read OpenRouter's: cost, or for a BYOK call
// the upstream cost (Kilo Code) or their sum (Cline).
func TestCostAsClientsReadIt(t *testing.T) {
	h, _, us := costHarness(t, "")
	type usage struct {
		Cost        *float64 `json:"cost"`
		IsBYOK      bool     `json:"is_byok"`
		CostDetails *struct {
			UpstreamInferenceCost *float64 `json:"upstream_inference_cost"`
		} `json:"cost_details"`
	}
	read := func(body string) (kilo, cline float64) {
		var r struct {
			Usage usage `json:"usage"`
		}
		_ = json.Unmarshal([]byte(body), &r)
		u := r.Usage
		var up float64
		if u.CostDetails != nil && u.CostDetails.UpstreamInferenceCost != nil {
			up = *u.CostDetails.UpstreamInferenceCost
		}
		cost := 0.0
		if u.Cost != nil {
			cost = *u.Cost
		}
		kilo, cline = cost, cost
		if u.IsBYOK {
			kilo, cline = up, cost+up
		}
		return kilo, cline
	}
	resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", ""))
	if kilo, cline := read(readBody(t, resp)); !near(kilo, 0.00102) || !near(cline, 0.00102) {
		t.Errorf("a configured price: Kilo %v, Cline %v", kilo, cline)
	}
	us.Script(testutil.Step{Usage: `{"prompt_tokens":1,"completion_tokens":1,"cost":0.01,"is_byok":true,"cost_details":{"upstream_inference_cost":0.2}}`})
	resp = h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "beta/m1", ""))
	if kilo, cline := read(readBody(t, resp)); !near(kilo, 0.2) || !near(cline, 0.21) {
		t.Errorf("a BYOK cost passed through: Kilo %v, Cline %v", kilo, cline)
	}
}
