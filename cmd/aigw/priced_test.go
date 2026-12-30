package main

import (
	"reflect"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
)

// TestPricedModels: the models the config names that a price applies to, which get their no_usage series at startup.
func TestPricedModels(t *testing.T) {
	cfg, err := config.Parse([]byte(`
metrics: { auth: none }
clients: [{ name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"] }]
backends:
  - name: static
    apis: { openai: { base_url: "http://static.example.com/v1" } }
    discovery: { enabled: false, models: [s1, s2] }
    costs: { prices: [{ model: s1, input: 1 }] }
  - name: forwarding
    apis: { openai: { base_url: "http://forwarding.example.com/v1" } }
    discovery: { unknown_models: forward }
    costs: { prices: [{ model: "f*", input: 1 }] }
  - name: discovered
    apis: { openai: { base_url: "http://discovered.example.com/v1" } }
    costs: { prices: [{ model: d1, input: 1 }] }
  - name: free
    apis: { openai: { base_url: "http://free.example.com/v1" } }
    discovery: { unknown_models: forward }
aliases:
  - { name: priced, target: forwarding/f1 }
  - { name: unpriced, target: forwarding/x1 }
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"static": {"s1"}, "forwarding": {"f1", "other"}}
	if got := pricedModels(cfg); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
