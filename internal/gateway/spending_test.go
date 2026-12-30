package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/spend"
	"github.com/Scrin/aigw/internal/testutil"
)

const (
	tokenLimited = "aigw_limited"
	tokenOneEuro = "aigw_eur_only"
)

// spendingBench is a gateway with a backend that bills in euros and one that bills in dollars, clients with spending
// limits, and a clock the test moves.
type spendingBench struct {
	*harness
	eu, us *testutil.Fake
	clk    *clock.Manual
}

// Every priced call costs 0.1, a flat fee: in euros at alpha, in dollars at beta. free is priced at 0 on both, and none
// has no price.
func newSpendingBench(t *testing.T) *spendingBench {
	t.Helper()
	b := &spendingBench{eu: testutil.NewFake("m1", "free", "none"), us: testutil.NewFake("m1", "free"), clk: clock.NewManual(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC))}
	t.Cleanup(b.eu.Close)
	t.Cleanup(b.us.Close)
	costs := func(currency string) string {
		return `    costs:
      currency: ` + currency + `
      prices:
        - { model: m1, input: 0, output: 0, request: 0.1 }
        - { model: free, input: 0, output: 0 }
`
	}
	b.harness = newHarness(t, harnessOptions{
		clients: `  - name: limited
    bearer_token_hashes: ["` + auth.HashToken(tokenLimited) + `"]
    limits: { spending: { daily: { EUR: 1, USD: 1.2 } } }
  - name: eur-only
    bearer_token_hashes: ["` + auth.HashToken(tokenOneEuro) + `"]
    limits: { spending: { daily: { EUR: 1, USD: 1 }, monthly: { EUR: 10 } } }
    costs: { responses: false }
`,
		backendYAML: map[string]string{"alpha": costs("EUR"), "beta": costs("USD")},
		extra:       "aliases: [{ name: chat, target: alpha/m1 }]\nlimits: { time_zone: Europe/Paris }\n",
		clock:       b.clk, spending: true,
	}, map[string]*testutil.Fake{"alpha": b.eu, "beta": b.us})
	return b
}

// chat makes one chat call and waits for its cost to be counted, which happens once the response is out.
func (b *spendingBench) chat(token, model, extra string) (*http.Response, string) {
	b.t.Helper()
	resp := b.post("/v1/chat/completions", token, fmt.Sprintf(chatBody, model, extra))
	body := readBody(b.t, resp)
	waitFor(b.t, "the call to end", func() bool { return b.metric("aigw_inflight_requests", nil) <= 0 })
	return resp, body
}

func (b *spendingBench) used(client string) float64 {
	return b.metric("aigw_client_spending_ratio", map[string]string{"aigw_client": client, "window": "daily"})
}

// TestSpendingLimitAcrossCurrencies is the limit end to end: with 1 EUR or 1.20 USD a day, spending 0.50 EUR leaves
// 0.60 USD, and the next call after that is refused, until midnight in limits.time_zone.
func TestSpendingLimitAcrossCurrencies(t *testing.T) {
	b := newSpendingBench(t)
	for range 5 {
		if resp, body := b.chat(tokenLimited, "alpha/m1", ""); resp.StatusCode != 200 {
			t.Fatalf("in euros: %d %s", resp.StatusCode, body)
		}
	}
	waitFor(t, "half the limit", func() bool { return b.used("limited") == 0.5 })
	for i := range 6 {
		if resp, body := b.chat(tokenLimited, "beta/m1", ""); resp.StatusCode != 200 {
			t.Fatalf("dollar call %d: %d %s", i+1, resp.StatusCode, body)
		}
	}
	waitFor(t, "all of the limit", func() bool { return b.used("limited") == 1 })
	before := len(b.eu.Received()) + len(b.us.Received())
	for _, model := range []string{"alpha/m1", "beta/m1", "chat"} {
		resp, body := b.chat(tokenLimited, model, "")
		e, _ := decode(t, body)["error"].(map[string]any)
		if resp.StatusCode != 429 || e["type"] != "insufficient_quota" || e["code"] != "insufficient_quota" ||
			e["message"] != "the daily spending limit is used up; it resets at 2026-12-31T00:00:00+01:00" {
			t.Errorf("%s, used up: %d %s", model, resp.StatusCode, body)
		}
		// 10:00 UTC is 11:00 in Paris: 13 hours to go.
		if resp.Header.Get("Retry-After") != "46800" || resp.Header.Get("x-should-retry") != "false" {
			t.Errorf("%s: Retry-After %q, x-should-retry %q", model, resp.Header.Get("Retry-After"), resp.Header.Get("x-should-retry"))
		}
	}
	if after := len(b.eu.Received()) + len(b.us.Received()); after != before {
		t.Errorf("a refused call reached a backend: %d requests more", after-before)
	}
	if v := b.metric("aigw_request_rejections_total", map[string]string{"aigw_client": "limited", "reason": "spending_limit"}); v != 3 {
		t.Errorf("refusals counted %v", v)
	}
	if v := b.metric("aigw_request_rejections_total", map[string]string{"aigw_alias": "chat", "reason": "spending_limit"}); v != 1 {
		t.Errorf("the alias's refusal counted %v", v)
	}
	refused := 0
	for _, s := range b.spansNamed("POST /v1/chat/completions") {
		if attr(s, "error.type") == "spending_limit" && attr(s, "aigw.spending.window") == "daily" {
			refused++
		}
	}
	if refused != 3 || !strings.Contains(b.logs.String(), `"outcome":"spending_limit"`) || !strings.Contains(b.logs.String(), `"spending_window":"daily"`) {
		t.Errorf("%d refusals on spans; logs:\n%s", refused, b.logs)
	}
	// Free models and the model list still work, and another client isn't affected.
	for _, model := range []string{"alpha/free", "beta/free"} {
		if resp, body := b.chat(tokenLimited, model, ""); resp.StatusCode != 200 {
			t.Errorf("%s with the limit used up: %d %s", model, resp.StatusCode, body)
		}
	}
	if resp := b.do("GET", "/v1/models", tokenLimited, "", nil); resp.StatusCode != 200 {
		t.Errorf("listing models with the limit used up: %d", resp.StatusCode)
	}
	if resp, body := b.chat(tokenAgent, "alpha/m1", ""); resp.StatusCode != 200 {
		t.Errorf("a client without a limit: %d %s", resp.StatusCode, body)
	}
	// An unpriced model may cost something, so it's refused.
	if resp, _ := b.chat(tokenLimited, "alpha/none", ""); resp.StatusCode != 429 {
		t.Errorf("an unpriced model with the limit used up: %d", resp.StatusCode)
	}
	b.clk.Set(time.Date(2026, 12, 30, 22, 59, 59, 500_000_000, time.UTC))
	if resp, _ := b.chat(tokenLimited, "alpha/m1", ""); resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "1" {
		t.Errorf("half a second before midnight: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	b.clk.Set(time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC))
	if v := b.used("limited"); v != 0 {
		t.Errorf("at midnight, before any call, %v of the limit is used", v)
	}
	if resp, body := b.chat(tokenLimited, "alpha/m1", ""); resp.StatusCode != 200 {
		t.Errorf("at midnight: %d %s", resp.StatusCode, body)
	}
}

// TestSpendingCurrency: a backend that bills in a currency one of the limit's windows doesn't list is refused, as its
// calls couldn't be counted, except for models priced at 0. The answer says which currency, never an amount.
func TestSpendingCurrency(t *testing.T) {
	b := newSpendingBench(t)
	resp, body := b.chat(tokenOneEuro, "beta/m1", "")
	e, _ := decode(t, body)["error"].(map[string]any)
	if resp.StatusCode != 403 || e["type"] != "permission_error" || e["code"] != "spending_currency" ||
		e["message"] != `model "beta/m1": this client's spending limit has no amount in USD, the currency its backend bills in` {
		t.Errorf("a currency the monthly limit doesn't list: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") != "" {
		t.Error("it says to come back, which doesn't help")
	}
	if len(b.us.Received()) > 1 { // the discovery poll
		t.Error("the refused call reached the backend")
	}
	for model, want := range map[string]int{"alpha/m1": 200, "beta/free": 200} {
		if resp, body := b.chat(tokenOneEuro, model, ""); resp.StatusCode != want {
			t.Errorf("%s: %d %s", model, resp.StatusCode, body)
		}
	}
	if v := b.metric("aigw_request_rejections_total", map[string]string{"aigw_client": "eur-only", "reason": "spending_currency"}); v != 1 {
		t.Errorf("refusals counted %v", v)
	}
}

// TestSpendingRefusalHidesAmounts: a client that doesn't see costs learns none from a refusal.
func TestSpendingRefusalHidesAmounts(t *testing.T) {
	b := newSpendingBench(t)
	b.eu.Script(testutil.Step{Usage: `{"prompt_tokens":1,"completion_tokens":1,"cost":7.25}`})
	b.chat(tokenOneEuro, "alpha/none", "") // costs what the backend says: more than a day's limit
	resp, body := b.chat(tokenOneEuro, "alpha/m1", "")
	if resp.StatusCode != 429 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for _, s := range []string{"7.25", "EUR", "10", "%"} {
		if strings.Contains(strings.ReplaceAll(body, "2026-12-31T00:00:00+01:00", ""), s) {
			t.Errorf("the refusal gives %q away: %s", s, body)
		}
	}
}

// TestSpendingUncounted: calls whose cost isn't known count as nothing, and are counted beside the limit, by reason. A
// call to a model priced at 0 cost nothing, however it ended.
func TestSpendingUncounted(t *testing.T) {
	b := newSpendingBench(t)
	for _, tc := range []struct {
		reason, model, extra string
		step                 testutil.Step
	}{
		{"no_price", "alpha/none", "", testutil.Step{}},
		{"no_usage", "alpha/m1", `,"stream":true`, testutil.Step{NoUsage: true}},
		{"bad_provider_cost", "alpha/none", "", testutil.Step{Usage: `{"prompt_tokens":1,"completion_tokens":1,"cost":"x"}`}},
		{"call_failed", "alpha/m1", "", testutil.Step{Status: 400}},
		{"", "alpha/free", "", testutil.Step{Status: 400}},
	} {
		b.eu.Script(tc.step)
		b.chat(tokenLimited, tc.model, tc.extra)
		if tc.reason == "" {
			continue
		}
		waitFor(t, tc.reason, func() bool {
			return b.metric("aigw_client_spending_uncounted_total", map[string]string{"aigw_client": "limited", "reason": tc.reason}) == 1
		})
	}
	if v := b.metric("aigw_client_spending_uncounted_total", map[string]string{"aigw_client": "limited"}); v != 4 {
		t.Errorf("uncounted calls %v, want 4", v)
	}
	if v := b.used("limited"); v != 0 {
		t.Errorf("calls of unknown cost used %v of the limit", v)
	}
	b.chat(tokenAgent, "alpha/none", "")
	if v := b.metric("aigw_client_spending_uncounted_total", map[string]string{"aigw_client": "agent"}); v > 0 {
		t.Errorf("a client without a limit: %v", v)
	}
}

// TestSpendingConcurrent: calls running when the limit is reached aren't cut, and all of them count: the overshoot is
// theirs. Nothing starts after.
func TestSpendingConcurrent(t *testing.T) {
	b := newSpendingBench(t)
	var ok, refused atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				resp := b.post("/v1/chat/completions", tokenLimited, fmt.Sprintf(chatBody, "alpha/m1", ""))
				_ = readBody(t, resp)
				switch resp.StatusCode {
				case 200:
					ok.Add(1)
				case 429:
					refused.Add(1)
				default:
					t.Errorf("status %d", resp.StatusCode)
				}
			}
		})
	}
	wg.Wait()
	waitFor(t, "every call counted", func() bool { return near(b.used("limited"), float64(ok.Load())/10) })
	// 10 calls use the limit up; at most the other 7 workers' were running by then.
	if n := ok.Load(); n < 10 || n > 17 || n+refused.Load() != 40 {
		t.Errorf("%d calls went through and %d were refused", n, refused.Load())
	}
}

var _ Spending = (*spend.Ledger)(nil)

// TestNoSpendingLimit: without a limit, the gateway counts what clients spend and refuses nothing.
func TestNoSpendingLimit(t *testing.T) {
	b := newSpendingBench(t)
	for range 15 {
		if resp, _ := b.chat(tokenAgent, "alpha/m1", ""); resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	if v := b.used("agent"); v != -1 {
		t.Errorf("a client without a limit has a ratio: %v", v)
	}
}
