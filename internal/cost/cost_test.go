package cost

import (
	"math"
	"slices"
	"testing"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

func f(v float64) *float64 { return &v }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestCompute(t *testing.T) {
	// Every class priced on its own: 1000 input tokens of which 200 cached and 100 written to a cache, 500 output
	// tokens of which 50 reasoning. Prices per million: input 1, cache read 0.1, cache write 1.25, output 4,
	// reasoning 8, and 0.001 a call.
	p := config.Price{Input: f(1), Output: f(4), CacheRead: f(0.1), CacheWrite: f(1.25), Reasoning: f(8), Request: f(0.001)}.Values()
	b := Compute(observe.Usage{Input: 1000, CacheRead: 200, CacheWrite: 100, Output: 500, Reasoning: 50}, p)
	want := Breakdown{Input: 700e-6, CacheRead: 20e-6, CacheWrite: 125e-6, Output: 1800e-6, Reasoning: 400e-6, Request: 0.001}
	for name, pair := range map[string][2]float64{
		"input": {b.Input, want.Input}, "cache_read": {b.CacheRead, want.CacheRead}, "cache_write": {b.CacheWrite, want.CacheWrite},
		"output": {b.Output, want.Output}, "reasoning": {b.Reasoning, want.Reasoning}, "request": {b.Request, want.Request},
	} {
		if !near(pair[0], pair[1]) {
			t.Errorf("%s: %v, want %v", name, pair[0], pair[1])
		}
	}
	if !near(b.Total(), 0.004045) || b.Clamped {
		t.Errorf("total %v (clamped %v), want 0.004045", b.Total(), b.Clamped)
	}
}

func TestComputeDefaultsAndEdges(t *testing.T) {
	// Unset cache prices cost what input does, reasoning what output does, and there's no per-call fee.
	p := config.Price{Input: f(2), Output: f(6)}.Values()
	if p.CacheRead != 2 || p.CacheWrite != 2 || p.Reasoning != 6 || p.Request != 0 {
		t.Errorf("defaults: %+v", p)
	}
	b := Compute(observe.Usage{Input: 1_000_000, CacheRead: 500_000, Output: 1_000_000, Reasoning: 250_000}, p)
	if !near(b.Total(), 8) {
		t.Errorf("with defaults, the split doesn't change the total: %v, want 8", b.Total())
	}
	// Embeddings report input tokens only.
	if b := Compute(observe.Usage{Input: 3}, config.Price{Input: f(0.02)}.Values()); !near(b.Total(), 0.06e-6) {
		t.Errorf("embeddings: %v", b.Total())
	}
	// Counts that don't add up are clamped, not priced negative.
	b = Compute(observe.Usage{Input: 10, CacheRead: 40, Output: 5, Reasoning: 9}, p)
	if !b.Clamped || b.Input != 0 || b.Output != 0 || !near(b.CacheRead, 80e-6) || !near(b.Reasoning, 54e-6) {
		t.Errorf("clamping: %+v", b)
	}
	// Free models are free, which is a known cost.
	if b := Compute(observe.Usage{Input: 100, Output: 100}, config.Price{Input: f(0), Output: f(0)}.Values()); b.Total() != 0 {
		t.Errorf("free: %v", b.Total())
	}
}

func TestDecide(t *testing.T) {
	usage := &observe.Usage{Input: 1_000_000, Output: 1_000_000}
	price := &config.PriceValues{Input: 1, Output: 2, CacheRead: 1, CacheWrite: 1, Reasoning: 2}
	reported := &api.ProviderCost{Amount: 0.5, Valid: true}
	cases := []struct {
		name     string
		usage    *observe.Usage
		price    *config.PriceValues
		provider *api.ProviderCost
		failed   bool
		want     Decision
	}{
		{"a configured price", usage, price, nil, false, Decision{Decision: DecisionLocal, Known: true, Amount: 3, Currency: "EUR", Source: SourceLocal}},
		{"a configured price over the backend's", usage, price, reported, false, Decision{Decision: DecisionLocalOverProvider, Known: true, Amount: 3, Currency: "EUR", Source: SourceLocal}},
		{"even over a malformed one", usage, price, &api.ProviderCost{}, false, Decision{Decision: DecisionLocalOverProvider, Known: true, Amount: 3, Currency: "EUR", Source: SourceLocal}},
		{"the backend's", usage, nil, reported, false, Decision{Decision: DecisionProvider, Known: true, Amount: 0.5, Currency: "EUR", Source: SourceProvider}},
		{"the backend's, without usage", nil, nil, reported, false, Decision{Decision: DecisionProvider, Known: true, Amount: 0.5, Currency: "EUR", Source: SourceProvider}},
		{"a price but no usage", nil, price, reported, false, Decision{Decision: DecisionNoUsage, Currency: "EUR", Missing: DecisionNoUsage}},
		{"neither", usage, nil, nil, false, Decision{Decision: DecisionNoPrice, Currency: "EUR", Missing: DecisionNoPrice}},
		{"a malformed reported cost", usage, nil, &api.ProviderCost{}, false, Decision{Decision: DecisionBadProviderCost, Currency: "EUR", Missing: DecisionBadProviderCost}},
		// A failed call without usage is neither a backend that doesn't report it nor a model without a price.
		{"a price, failed before usage", nil, price, nil, true, Decision{Decision: DecisionCallFailed, Currency: "EUR", Missing: DecisionCallFailed}},
		{"no price, failed before usage", nil, nil, nil, true, Decision{Decision: DecisionCallFailed, Currency: "EUR", Missing: DecisionCallFailed}},
		{"a price, failed after usage", usage, price, nil, true, Decision{Decision: DecisionLocal, Known: true, Amount: 3, Currency: "EUR", Source: SourceLocal}},
		{"the backend's, failed", nil, nil, reported, true, Decision{Decision: DecisionProvider, Known: true, Amount: 0.5, Currency: "EUR", Source: SourceProvider}},
		{"no price, failed after usage", usage, nil, nil, true, Decision{Decision: DecisionNoPrice, Currency: "EUR", Missing: DecisionNoPrice}},
	}
	for _, c := range cases {
		got := Decide(c.usage, c.price, c.provider, "EUR", c.failed)
		got.Breakdown = nil
		if got != c.want {
			t.Errorf("%s:\n got  %+v\n want %+v", c.name, got, c.want)
		}
	}
	if d := Decide(usage, price, nil, "EUR", false); d.Breakdown == nil || !near(d.Breakdown.Output, 2) {
		t.Errorf("a computed cost keeps its breakdown: %+v", d.Breakdown)
	}
}

func TestDecideBYOK(t *testing.T) {
	up := 0.25
	d := Decide(&observe.Usage{}, nil, &api.ProviderCost{Amount: 0.01, Valid: true, BYOK: true, Upstream: &up}, "USD", false)
	if !near(d.Amount, 0.26) || d.Upstream == nil || *d.Upstream != 0.25 {
		t.Errorf("a BYOK call costs the fee and the provider's charge: %+v", d)
	}
	// Without BYOK, an upstream figure is informational only: cost already includes it.
	if d := Decide(&observe.Usage{}, nil, &api.ProviderCost{Amount: 0.3, Valid: true, Upstream: &up}, "USD", false); d.Amount != 0.3 || d.Upstream != nil {
		t.Errorf("not BYOK: %+v", d)
	}
}

func TestForClient(t *testing.T) {
	if c := (Decision{Known: true, Amount: 1, Currency: "EUR", Source: SourceLocal}).ForClient(); *c != (api.Cost{Amount: 1, Currency: "EUR", Local: true}) {
		t.Errorf("local: %+v", c)
	}
	if c := (Decision{Known: true, Amount: 1, Currency: "USD", Source: SourceProvider}).ForClient(); *c != (api.Cost{Amount: 1, Currency: "USD"}) {
		t.Errorf("provider: %+v", c)
	}
	if c := (Decision{Missing: DecisionNoPrice}).ForClient(); !c.Unknown {
		t.Errorf("unknown: %+v", c)
	}
}

func TestDecisionsMatchTheFixedSet(t *testing.T) {
	ours := []string{DecisionLocal, DecisionLocalOverProvider, DecisionProvider, DecisionNoPrice, DecisionNoUsage, DecisionBadProviderCost, DecisionCallFailed}
	if !slices.Equal(ours, observe.CostDecisions) {
		t.Errorf("observe.CostDecisions %v, cost's %v", observe.CostDecisions, ours)
	}
	if !slices.Equal([]string{SourceLocal, SourceProvider}, observe.CostSources) {
		t.Errorf("observe.CostSources %v", observe.CostSources)
	}
}

func TestComputedCostsAreTidy(t *testing.T) {
	// 5 × 0.1 + 17 × 0.01 + 10 × 0.4 millionths is 4.669999999999999e-06 in plain floats, and with 11 output tokens
	// 5.070000000000001e-06.
	b := Compute(observe.Usage{Input: 22, CacheRead: 17, Output: 10}, config.Price{Input: f(0.1), Output: f(0.4), CacheRead: f(0.01)}.Values())
	if b.Total() != 4.67e-06 {
		t.Errorf("total %v", b.Total())
	}
	d := Decide(&observe.Usage{Input: 22, CacheRead: 17, Output: 11}, &config.PriceValues{Input: 0.1, Output: 0.4, CacheRead: 0.01, CacheWrite: 0.1, Reasoning: 0.4}, nil, "EUR", false)
	if d.Amount != 5.07e-06 {
		t.Errorf("amount %v", d.Amount)
	}
}
