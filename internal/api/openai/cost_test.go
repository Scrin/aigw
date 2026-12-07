package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/sse"
)

const openRouterUsage = `{"prompt_tokens":194,"completion_tokens":2,"total_tokens":196,"cost":0.95,"is_byok":true,
	"prompt_tokens_details":{"cached_tokens":10,"cache_write_tokens":100},"cost_details":{"upstream_inference_cost":19}}`

func TestObserversReadReportedCosts(t *testing.T) {
	check := func(what string, obs api.Observation) {
		t.Helper()
		pc := obs.ProviderCost
		if pc == nil || !pc.Valid || pc.Amount != 0.95 || !pc.BYOK || pc.Upstream == nil || *pc.Upstream != 19 {
			t.Errorf("%s: %+v", what, pc)
		}
	}
	chat := &chatObserver{}
	chat.Body([]byte(`{"id":"gen-1","model":"m","choices":[],"usage":` + openRouterUsage + `}`))
	check("chat body", chat.Result())
	if u := chat.Result().Usage; u.CacheRead != 10 || u.CacheWrite != 100 {
		t.Errorf("OpenRouter's cache_write_tokens: %+v", u)
	}
	stream := &chatObserver{}
	if info := stream.Event(sse.Event{Data: []byte(`{"id":"gen-1","choices":[],"usage":` + openRouterUsage + `}`), HasData: true}); !info.Usage {
		t.Error("the usage chunk is reported")
	}
	check("chat stream", stream.Result())
	responses := &responsesObserver{}
	responses.Event(sse.Event{Name: "response.completed", HasData: true, Data: []byte(`{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":5,"output_tokens":1,"cost":0.95,"is_byok":true,"cost_details":{"upstream_inference_cost":19}}}}`)})
	check("responses event", responses.Result())
	emb := &embeddingsObserver{}
	emb.Body([]byte(`{"model":"e","usage":{"prompt_tokens":3,"cost":0.95,"is_byok":true,"cost_details":{"upstream_inference_cost":19}}}`))
	check("embeddings", emb.Result())

	for body, want := range map[string]*api.ProviderCost{
		`{"usage":{"prompt_tokens":1}}`:               nil,
		`{"usage":{"prompt_tokens":1,"cost":null}}`:   nil,
		`{"usage":{"prompt_tokens":1,"cost":"0.1"}}`:  {},
		`{"usage":{"prompt_tokens":1,"cost":-1}}`:     {},
		`{"usage":{"prompt_tokens":1,"cost":0.0001}}`: {Amount: 0.0001, Valid: true},
	} {
		o := &chatObserver{}
		o.Body([]byte(body))
		got := o.Result().ProviderCost
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("%s: %+v, want %+v", body, got, want)
		}
	}
}

func TestOpenRouterAskingForUsage(t *testing.T) {
	if req := parse(t, opChat, `{"model":"a/m","stream":true,"usage":{"include":true},"messages":[]}`); !req.WantsUsage {
		t.Error("usage.include asks for usage, as OpenRouter's clients may still send it")
	}
	if req := parse(t, opChat, `{"model":"a/m","stream":true,"messages":[]}`); req.WantsUsage {
		t.Error("nothing asked")
	}
}

// usageOf decodes the usage object of a JSON response or chunk.
func usageOf(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m struct {
		Usage    map[string]any `json:"usage"`
		Response *struct {
			Usage map[string]any `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
	if m.Response != nil {
		return m.Response.Usage
	}
	return m.Usage
}

func TestPresentersWriteCosts(t *testing.T) {
	body := []byte(`{"id":"gen-1","model":"m","choices":[],"usage":` + openRouterUsage + `}`)
	present := func(o api.PresentOptions, c *api.Cost) map[string]any {
		p := inbound{}.NewPresenter(parse(t, opChat, `{"model":"a/m","messages":[]}`), o)
		p.SetCost(c)
		return usageOf(t, p.Body(body))
	}
	// A computed cost replaces the backend's: cost, currency, is_byok false, no cost_details.
	u := present(api.PresentOptions{}, &api.Cost{Amount: 0.0000043, Currency: "EUR", Local: true})
	if u["cost"] != 0.0000043 || u["cost_currency"] != "EUR" || u["is_byok"] != false || u["cost_details"] != nil || u["prompt_tokens"] != float64(194) {
		t.Errorf("local: %v", u)
	}
	// A cost the backend reported stays as it sent it, with the currency added.
	u = present(api.PresentOptions{}, &api.Cost{Amount: 19.95, Currency: "USD"})
	if u["cost"] != 0.95 || u["is_byok"] != true || u["cost_details"] == nil || u["cost_currency"] != "USD" {
		t.Errorf("provider: %v", u)
	}
	// An unknown cost removes a cost aigw can't stand behind.
	u = present(api.PresentOptions{}, &api.Cost{Unknown: true})
	if _, ok := u["cost"]; ok {
		t.Errorf("unknown: %v", u)
	}
	// A client that doesn't see costs gets none, the backend's included.
	u = present(api.PresentOptions{HideCosts: true}, &api.Cost{Amount: 1, Currency: "USD", Local: true})
	for _, k := range costFields {
		if _, ok := u[k]; ok {
			t.Errorf("hidden: %s left in %v", k, u)
		}
	}
	// With costs off, nothing is set, and the backend's fields pass through untouched.
	p := inbound{}.NewPresenter(parse(t, opChat, `{"model":"a/m","messages":[]}`), api.PresentOptions{})
	if got := p.Body(body); string(got) != string(body) {
		t.Errorf("untouched: %s", got)
	}
}

func TestStreamAndResponsesCosts(t *testing.T) {
	cost := &api.Cost{Amount: 0.0125, Currency: "EUR", Local: true}
	// A stream's usage chunk, for a client that asked for usage.
	p := inbound{}.NewPresenter(parse(t, opChat, `{"model":"a/m","stream":true,"stream_options":{"include_usage":true},"messages":[]}`), api.PresentOptions{})
	p.SetCost(cost)
	out, _ := p.Event(sse.Event{HasData: true, Data: []byte(`{"id":"c","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)})
	if u := usageOf(t, out[0].Data); u["cost"] != 0.0125 || u["cost_currency"] != "EUR" {
		t.Errorf("usage chunk: %s", out[0].Data)
	}
	// A content chunk without usage is left alone.
	chunk := `{"id":"c","choices":[{"index":0,"delta":{"content":"hi"}}]}`
	if out, _ := p.Event(sse.Event{HasData: true, Data: []byte(chunk)}); string(out[0].Data) != chunk {
		t.Errorf("content chunk changed: %s", out[0].Data)
	}
	// The Responses API: the body's usage, and the completed event's.
	rp := inbound{}.NewPresenter(parse(t, opResponses, `{"model":"a/m","input":"hi"}`), api.PresentOptions{})
	rp.SetCost(cost)
	if u := usageOf(t, rp.Body([]byte(`{"id":"r","usage":{"input_tokens":1}}`))); u["cost"] != 0.0125 {
		t.Errorf("responses body: %v", u)
	}
	ev, _ := rp.Event(sse.Event{Name: "response.completed", HasData: true, Data: []byte(`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":1}}}`)})
	if u := usageOf(t, ev[0].Data); u["cost"] != 0.0125 || u["cost_currency"] != "EUR" {
		t.Errorf("responses event: %s", ev[0].Data)
	}
	// Embeddings.
	ep := inbound{}.NewPresenter(parse(t, opEmbeddings, `{"model":"a/e","input":"hi"}`), api.PresentOptions{})
	ep.SetCost(cost)
	if u := usageOf(t, ep.Body([]byte(`{"model":"e","usage":{"prompt_tokens":3}}`))); u["cost"] != 0.0125 {
		t.Errorf("embeddings: %v", u)
	}
}

func TestNumbers(t *testing.T) {
	for v, want := range map[float64]string{
		0.0000125: "0.0000125", 1.1e-06 + 3.2e-06: "0.0000043", 3: "3", 0: "0", 1234.5: "1234.5",
	} {
		if got := string(plainNumber(v)); got != want {
			t.Errorf("plainNumber(%v) = %s, want %s", v, got, want)
		}
	}
	for v, want := range map[float64]string{
		0.15: "0.00000015", 2.5: "0.0000025", 3: "0.000003", 1234.5: "0.0012345", 0: "0", 15000000: "15",
	} {
		if got := perToken(v); got != want {
			t.Errorf("perToken(%v) = %s, want %s", v, got, want)
		}
	}
}

func TestPricingInModelList(t *testing.T) {
	m := api.ListedModel{
		ID: "chat", Backend: "eu", Info: api.ModelInfo{API: Name, Raw: json.RawMessage(`{"id":"m","pricing":{"prompt":"1"}}`)},
		Pricing: &api.Pricing{Input: 0.15, Output: 0.6, CacheRead: 0.015, CacheWrite: 0.15, Reasoning: 0.6, Currency: "EUR"},
	}
	p, _ := json.Marshal(modelEntry(m)["pricing"])
	if want := `{"completion":"0.0000006","currency":"EUR","input_cache_read":"0.000000015","input_cache_write":"0.00000015","internal_reasoning":"0.0000006","prompt":"0.00000015"}`; string(p) != want {
		t.Errorf("pricing:\n got  %s\n want %s", p, want)
	}
	m.Pricing.Request = 0.002
	if pr := modelEntry(m)["pricing"].(map[string]any); pr["request"] != "0.002" {
		t.Errorf("request fee: %v", pr["request"])
	}
	// Without a configured price the backend's own pricing passes through, unless the client doesn't see costs.
	m.Pricing = nil
	if pr, _ := json.Marshal(modelEntry(m)["pricing"]); !strings.Contains(string(pr), `"prompt":"1"`) {
		t.Errorf("backend's pricing: %s", pr)
	}
	m.HidePricing = true
	if _, ok := modelEntry(m)["pricing"]; ok {
		t.Error("hidden pricing")
	}
}
