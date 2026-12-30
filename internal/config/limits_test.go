package config

import (
	"math"
	"strings"
	"testing"
	"time"
)

// TestAmountsUsed: each currency is a part of the same allowance, so what's spent in one leaves less in the other.
func TestAmountsUsed(t *testing.T) {
	limit := Amounts{"EUR": 1, "USD": 1.2}
	for _, tc := range []struct {
		name  string
		spent map[string]float64
		want  float64
	}{
		{"nothing", nil, 0},
		{"half, in euros", map[string]float64{"EUR": 0.5}, 0.5},
		{"half, in dollars", map[string]float64{"USD": 0.6}, 0.5},
		{"both", map[string]float64{"EUR": 0.5, "USD": 0.3}, 0.75},
		{"all of it, across both", map[string]float64{"EUR": 0.5, "USD": 0.6}, 1},
		{"past it", map[string]float64{"EUR": 1.04}, 1.04},
		{"a currency the limit doesn't list", map[string]float64{"GBP": 100, "EUR": 0.25}, 0.25},
	} {
		if got := limit.Used(tc.spent); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// Ten calls of 0.1 add up to 0.9999999999999999 as floats, and use up a limit of 1 all the same.
	sum := 0.0
	for range 10 {
		sum += 0.1
	}
	if sum == 1 || (Amounts{"EUR": 1}).Used(map[string]float64{"EUR": sum}) != 1 {
		t.Errorf("ten calls of 0.1 (%v) are %v of a limit of 1", sum, (Amounts{"EUR": 1}).Used(map[string]float64{"EUR": sum}))
	}
	if got := (Amounts{"EUR": math.SmallestNonzeroFloat64}).Used(map[string]float64{"EUR": 1}); math.IsInf(got, 0) || got < 1 {
		t.Errorf("a tiny limit's use: %v", got)
	}
}

func TestSpendingLimits(t *testing.T) {
	var none *SpendingLimits
	if none.Windows() != nil || none.Unlisted("EUR") != nil || none.Clone() != nil || !none.Equal(nil) {
		t.Error("no limit isn't none")
	}
	l := &SpendingLimits{Daily: Amounts{"EUR": 1, "USD": 1.2}, Monthly: Amounts{"EUR": 20}}
	if w := l.Windows(); len(w) != 2 || w[0].Window != WindowDaily || w[1].Window != WindowMonthly {
		t.Errorf("windows: %+v", w)
	}
	if u := l.Unlisted("EUR"); u != nil {
		t.Errorf("EUR unlisted in %v", u)
	}
	if u := l.Unlisted("USD"); len(u) != 1 || u[0] != WindowMonthly {
		t.Errorf("USD unlisted in %v", u)
	}
	c := l.Clone()
	if !c.Equal(l) || c.Equal(nil) || none.Equal(l) {
		t.Error("a clone isn't equal, or no limit is")
	}
	c.Daily["EUR"] = 2
	if l.Daily["EUR"] != 1 || c.Equal(l) {
		t.Error("a clone shares its amounts")
	}
}

func TestPriceFree(t *testing.T) {
	zero, some := 0.0, 0.5
	for _, tc := range []struct {
		p    Price
		want bool
	}{
		{Price{Input: &zero, Output: &zero}, true},
		{Price{Input: &zero, Output: &some}, false},
		{Price{Input: &zero, Output: &zero, Request: &some}, false},
		{Price{Input: &zero, Output: &zero, CacheWrite: &some}, false},
	} {
		if tc.p.Free() != tc.want {
			t.Errorf("%+v: free %v", tc.p.Values(), tc.p.Free())
		}
	}
}

func TestLimitsValid(t *testing.T) {
	cfg := mustParse(t, clientWith("    limits: { spending: { daily: { EUR: 1, USD: 1.2 }, monthly: { EUR: 20, USD: 24 } } }")+
		"limits: { time_zone: Europe/Paris }\n")
	s, _ := cfg.FileClientSet().Settings("laptop")
	if s.Spending == nil || s.Spending.Daily["USD"] != 1.2 || s.Spending.Weekly != nil || s.Spending.Monthly["EUR"] != 20 {
		t.Errorf("the client's limits: %+v", s.Spending)
	}
	if cfg.Limits.Location().String() != "Europe/Paris" || !cfg.LimitsSpending() || !cfg.CountsSpending() || cfg.KeepsSpending() {
		t.Errorf("limits: %+v", cfg.Limits)
	}
	cfg = mustParse(t, minimal)
	if cfg.Limits.Location() != time.UTC || cfg.LimitsSpending() || cfg.CountsSpending() || cfg.Clients[0].Limits != nil {
		t.Errorf("limits by default: %+v", cfg.Limits)
	}
}

// TestKeepsSpending: with a store, spending is kept unless it's turned off.
func TestKeepsSpending(t *testing.T) {
	const store = "store: { driver: sqlite, sqlite: { path: /tmp/a.db }"
	for yaml, want := range map[string]struct{ keeps, counts bool }{
		"": {false, false},
		"store: { spending: { enabled: false } }\n": {false, false},
		store + " }\n": {true, true},
		store + ", spending: { enabled: true } }\n":                              {true, true},
		store + ", spending: { enabled: false } }\n":                             {false, false},
		store + ", spending: { enabled: false }, clients: { enabled: true } }\n": {false, true},
	} {
		cfg := mustParse(t, minimal+yaml)
		if cfg.KeepsSpending() != want.keeps || cfg.CountsSpending() != want.counts {
			t.Errorf("%q: keeps %v, counts %v", yaml, cfg.KeepsSpending(), cfg.CountsSpending())
		}
		if cfg.Store.Spending.FlushInterval.D() != time.Second {
			t.Errorf("%q: flush interval %v", yaml, cfg.Store.Spending.FlushInterval)
		}
	}
}

func TestLimitsInvalid(t *testing.T) {
	const at = "clients[laptop].limits"
	for lines, want := range map[string]string{
		"    limits: {}":                                              at + ": has no entries, which would mean no limit",
		"    limits: { spending: {} }":                                at + ".spending: has no entries, which would mean no limit",
		"    limits: { spending: { daily: {} } }":                     at + ".spending.daily: has no entries, which would mean no limit",
		"    limits: { spending: { daily: { EUR: 1 }, weekly: {} } }": at + ".spending.weekly: has no entries",
		"    limits: { spending: { daily: { EUR: 0 } } }":             at + ".spending.daily.EUR: must be more than 0",
		"    limits: { spending: { daily: { EUR: -1 } } }":            at + ".spending.daily.EUR: must be more than 0",
		"    limits: { spending: { daily: { EUR: } } }":               at + ".spending.daily.EUR: must be more than 0",
		"    limits: { spending: { monthly: { EUR: .inf } } }":        at + ".spending.monthly.EUR: isn't a finite number",
		"    limits: { spending: { monthly: { EUR: .nan } } }":        at + ".spending.monthly.EUR: isn't a finite number",
		"    limits: { spending: { daily: { eur: 1 } } }":             at + `.spending.daily: "eur" isn't an ISO 4217 code`,
		"    limits: { spending: { yearly: { EUR: 1 } } }":            "field yearly not found",
		"    limits: { spending: { daily: 5 } }":                      "cannot unmarshal",
		"    limits: { spending: { daily: { EUR: 1, EUR: 2 } } }":     `"EUR" already defined`,
		"    limits:":                  at + ": has no entries, which would mean no limit",
		"    limits:\n      spending:": at + ".spending: has no entries, which would mean no limit",
		"    limits:\n      spending:\n        daily:\n          # EUR: 1":          at + ".spending.daily: has no entries, which would mean no limit",
		"    limits:\n      spending:\n        daily: { EUR: 1 }\n        monthly:": at + ".spending.monthly: has no entries",
	} {
		if msg := parseErr(t, clientWith(lines)); !strings.Contains(msg, want) {
			t.Errorf("%q:\n  got  %s\n  want %s", lines, msg, want)
		}
	}
	const limited = "    limits: { spending: { daily: { EUR: 1 } } }"
	for yaml, want := range map[string]string{
		"costs: { enabled: false }\n":                   at + ".spending: needs cost tracking",
		"limits: { time_zone: Mars/Olympus }\n":         `limits.time_zone: "Mars/Olympus" isn't a time zone`,
		"limits: { time_zone: '' }\n":                   "limits.time_zone: must be an IANA name",
		"limits: { time_zone: Local }\n":                "limits.time_zone: must be an IANA name",
		"store: { spending: { enabled: true } }\n":      "store.spending.enabled: needs a store",
		"store: { spending: { flush_interval: 0s } }\n": "store.spending.flush_interval: must be more than 0",
	} {
		if msg := parseErr(t, clientWith(limited)+yaml); !strings.Contains(msg, want) {
			t.Errorf("%q:\n  got  %s\n  want %s", yaml, msg, want)
		}
	}
	// Without a limit, costs may be off.
	mustParse(t, minimal+"costs: { enabled: false }\n")
}

// TestCheckStoreClientLimits: a client made in the web UI is checked as a file's is, so one with a limit doesn't come
// into force without it when costs are turned off.
func TestCheckStoreClientLimits(t *testing.T) {
	c := Client{Name: "c", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}, Limits: &ClientLimits{Spending: &SpendingLimits{Daily: Amounts{"EUR": 1}}}}
	if err := mustParse(t, minimal).CheckStoreClient(&c); err != nil {
		t.Error(err)
	}
	if err := mustParse(t, minimal+"costs: { enabled: false }\n").CheckStoreClient(&c); err == nil || !strings.Contains(err.Error(), "limits.spending: needs cost tracking") {
		t.Errorf("a limit without costs: %v", err)
	}
	c.Limits.Spending.Daily = Amounts{"EUR": -1}
	if err := mustParse(t, minimal).CheckStoreClient(&c); err == nil || !strings.Contains(err.Error(), "limits.spending.daily.EUR: must be more than 0") {
		t.Errorf("a negative limit: %v", err)
	}
}

func TestEffectiveLimits(t *testing.T) {
	raw := `
clients:
  - name: ci
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"]
    limits: { spending: { monthly: { EUR: 20, USD: 24 }, daily: { EUR: 1.5 } } }
  - name: eu-only
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000bb"]
    backends: [eu]
    limits: { spending: { daily: { EUR: 1 } } }
  - name: free
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000cc"]
metrics: { auth: none }
backends:
  - name: eu
    apis: { openai: { base_url: "http://eu.example.com/v1" } }
    costs: { currency: EUR, prices: [{ model: "*", input: 0.5, output: 1.5 }] }
  - name: eu2
    apis: { openai: { base_url: "http://eu2.example.com/v1" } }
    costs: { currency: EUR }
  - name: us
    apis: { openai: { base_url: "http://us.example.com/v1" } }
`
	report := func(raw string) map[string]Setting {
		lines, err := Effective(mustParse(t, raw), []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Setting{}
		for _, l := range lines {
			got[l.Key] = l
		}
		return got
	}
	got := report(raw)
	for key, want := range map[string]Setting{
		"clients[ci].limits.spending.daily":                            {Value: "{ EUR: 1.5 }", Source: FromConfig},
		"clients[ci].limits.spending.weekly":                           {Value: "(no limit)", Source: FromDefault},
		"clients[ci].limits.spending.monthly":                          {Value: "{ EUR: 20, USD: 24 }", Source: FromConfig},
		"clients[ci].effective.limits.spending.refused_backends":       {Value: "us (no USD in daily): calls are refused, except for models priced at 0", Source: FromDerived},
		"clients[ci].effective.limits.spending.unpriced_backends":      {Value: "eu2: no prices, so a call counts only when the backend reports its cost", Source: FromDerived},
		"clients[eu-only].effective.limits.spending.refused_backends":  {Value: "(none)", Source: FromDerived},
		"clients[eu-only].effective.limits.spending.unpriced_backends": {Value: "(none)", Source: FromDerived},
		"clients[free].limits":                                         {Value: "(no limit)", Source: FromDefault},
		"limits.time_zone":                                             {Value: "UTC", Source: FromDefault},
		"limits.effective.spending_counted":                            {Value: "in memory: a restart resets it to zero", Source: FromDerived},
		"store.spending.enabled":                                       {Value: "false", Source: FromDefault},
	} {
		if l := got[key]; l.Value != want.Value || l.Source != want.Source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, want.Value, want.Source)
		}
	}
	if l, ok := got["clients[free].effective.limits.spending.refused_backends"]; ok {
		t.Errorf("a client without a limit: %+v", l)
	}
	got = report(raw + "store: { driver: sqlite, sqlite: { path: /tmp/a.db } }\n")
	if v := got["limits.effective.spending_counted"].Value; v != "in the store: it survives a restart" {
		t.Errorf("with a store: %q", v)
	}
	if v := got["store.spending.enabled"].Value; v != "true" {
		t.Errorf("store.spending.enabled with a store: %q", v)
	}
	if _, ok := report(minimal)["limits.effective.spending_counted"]; ok {
		t.Error("spending counted without a limit or a store")
	}
}
