package config

import (
	"strings"
	"testing"
)

func TestEffective(t *testing.T) {
	raw := minimal + "server: { listen: ':9000' }\n"
	cfg := mustParse(t, raw)
	lines, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, l := range lines {
		got[l.Key] = l
	}
	check := func(key, value, source string) {
		t.Helper()
		l, ok := got[key]
		if !ok {
			t.Errorf("%s missing", key)
			return
		}
		if l.Value != value || l.Source != source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, value, source)
		}
	}
	check("server.listen", `:9000`, FromConfig)
	check("server.shutdown_grace", "30s", FromDefault)
	check("backends[ollama].effective.timeouts.request", "10m0s", "inherited from timeouts.request")
	check("clients[laptop].effective.max_request_body", "32MiB", "inherited from server.max_request_body")
	l := got["clients[laptop].bearer_token_hashes"]
	if strings.Contains(l.Value, "0000000000aa") || l.Source != FromConfig {
		t.Errorf("hash not masked or wrong source: %+v", l)
	}
	if v := got["metrics.auth"].Value; v == "" || strings.Contains(v, "0000000000bb") {
		t.Errorf("metrics.auth missing or unmasked: %q", v)
	}
}

func TestEffectiveAliases(t *testing.T) {
	raw := minimal + `  - name: legacy
    apis: { openai: { base_url: "http://legacy.example.com/v1" } }
    discovery: { enabled: false, models: [m1] }
clients:
  - name: laptop
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"]
  - name: narrow
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000cc"]
    backends: [ollama]
aliases:
  - { name: chat, target: ollama/gemma4:e2b }
  - { name: old, target: legacy/m1 }
`
	raw = strings.Replace(raw, "clients:\n  - name: laptop\n    bearer_token_hashes: [\"sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa\"]\nmetrics:", "metrics:", 1)
	cfg := mustParse(t, raw)
	lines, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, l := range lines {
		got[l.Key] = l
	}
	for key, want := range map[string]Setting{
		"aliases[chat].target":                   {Value: "ollama/gemma4:e2b", Source: FromConfig},
		"aliases[chat].effective.clients":        {Value: "laptop, narrow", Source: FromDerived},
		"aliases[old].effective.clients":         {Value: "laptop", Source: FromDerived},
		"aliases[old].effective.target_listing":  {Value: "static: on the backend's model list", Source: FromDerived},
		"aliases[chat].effective.target_listing": {Value: "discovered: whether the backend lists it shows at runtime (aigw_alias_target_available)", Source: FromDerived},
		"metrics.labels.alias":                   {Value: "true", Source: FromDefault},
	} {
		l := got[key]
		if l.Value != want.Value || l.Source != want.Source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, want.Value, want.Source)
		}
	}
}

func TestEffectiveCosts(t *testing.T) {
	raw := `
clients:
  - name: hidden
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"]
    costs: { responses: false }
metrics: { auth: none }
backends:
  - name: eu
    apis: { openai: { base_url: "http://eu.example.com/v1" } }
    costs: { currency: EUR, prices: [{ model: "*", input: 0.5, output: 1.5 }] }
  - name: us
    apis: { openai: { base_url: "http://us.example.com/v1" } }
aliases: [{ name: chat, target: eu/m1 }, { name: other, target: us/m1 }]
`
	cfg := mustParse(t, raw)
	lines, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, l := range lines {
		got[l.Key] = l
	}
	for key, want := range map[string]Setting{
		"costs.currency":                            {Value: "USD", Source: FromDefault},
		"backends[eu].effective.costs.currency":     {Value: "EUR", Source: FromConfig},
		"backends[us].effective.costs.currency":     {Value: "USD", Source: "inherited from costs.currency"},
		"backends[eu].effective.costs.prices[*]":    {Value: "EUR per million tokens: input 0.5, output 1.5, cache_read 0.5, cache_write 0.5, reasoning 1.5; request 0 per call", Source: FromConfig},
		"clients[hidden].effective.costs.responses": {Value: "false", Source: FromConfig},
		"aliases[chat].effective.price":             {Value: "EUR per million tokens: input 0.5, output 1.5, cache_read 0.5, cache_write 0.5, reasoning 1.5; request 0 per call (prices[*])", Source: FromDerived},
		"aliases[other].effective.price":            {Value: "(none: no price entry matches; a cost the backend reports is used)", Source: FromDerived},
	} {
		if l := got[key]; l.Value != want.Value || l.Source != want.Source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, want.Value, want.Source)
		}
	}
}
