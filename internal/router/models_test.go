package router

import (
	"slices"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/config"
)

// filtered is a registry whose backends have filters: a discovered one, one that forwards, one not yet ready.
func filtered(t *testing.T) (*backend.Registry, *config.Config) {
	t.Helper()
	cfg, err := config.Parse([]byte(`
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
  - name: ollama
    apis: { openai: { base_url: "http://o.example.com/v1" } }
    discovery: { include: [a, b, c] }
  - name: fwd
    apis: { openai: { base_url: "http://f.example.com/v1" } }
    discovery: { exclude: ["*-base"], unknown_models: forward }
  - name: cold
    apis: { openai: { base_url: "http://c.example.com/v1" } }
aliases:
  - { name: chat, target: ollama/a }
  - { name: third, target: ollama/c }
  - { name: far, target: fwd/x }
`))
	if err != nil {
		t.Fatal(err)
	}
	reg := backend.NewRegistry(cfg)
	reg.Update("ollama", backend.Filter([]api.ModelInfo{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, []string{"a", "b", "c"}, nil), true, time.Now())
	reg.Update("fwd", []api.ModelInfo{{ID: "listed"}}, true, time.Now())
	return reg, cfg
}

// TestResolveModels: a model the client's restriction leaves out answers as a missing one would, and only the reason
// tells them apart; the backend's filter bounds forwarded names too.
func TestResolveModels(t *testing.T) {
	reg, cfg := filtered(t)
	r := New(reg, cfg)
	noCD := config.Access{Models: &config.ModelFilter{Exclude: []string{"ollama/c", "ollama/d"}}}
	onlyA := config.Access{Models: &config.ModelFilter{Include: []string{"ollama/a"}}}
	noFwdX := config.Access{Models: &config.ModelFilter{Exclude: []string{"fwd/x*"}}}
	coldBlocked := config.Access{Models: &config.ModelFilter{Exclude: []string{"cold/m"}}}
	// R4: a pattern for a backend the client may not use; the backend's refusal comes first.
	noVllmButPattern := config.Access{Backends: []string{"ollama"}, Models: &config.ModelFilter{Include: []string{"fwd/x"}}}
	cases := []struct {
		model  string
		access config.Access
		want   Route
		reason string
	}{
		{"ollama/a", noCD, Route{Backend: "ollama", Model: "a"}, ""},
		{"ollama/c", noCD, Route{Backend: "ollama", Model: "c"}, ReasonModelNotAllowed},
		// Left out by the backend's filter and the client's: it doesn't exist, which wins.
		{"ollama/d", noCD, Route{Backend: "ollama", Model: "d"}, ReasonUnknownModel},
		{"ollama/e", noCD, Route{Backend: "ollama", Model: "e"}, ReasonUnknownModel},
		{"ollama/b", onlyA, Route{Backend: "ollama", Model: "b"}, ReasonModelNotAllowed},
		// An allowlist covers every backend: a model on another one isn't on it.
		{"fwd/listed", onlyA, Route{Backend: "fwd", Model: "listed"}, ReasonModelNotAllowed},
		// Forwarded names: the backend's filter bounds them, then the client's.
		{"fwd/anything", config.Access{}, Route{Backend: "fwd", Model: "anything", Forwarded: true}, ""},
		{"fwd/anything-base", config.Access{}, Route{Backend: "fwd", Model: "anything-base"}, ReasonUnknownModel},
		{"fwd/x1", noFwdX, Route{Backend: "fwd", Model: "x1"}, ReasonModelNotAllowed},
		// A blocked model on a backend not yet ready gets the 503 every name there gets: nothing tells it apart.
		{"cold/m", coldBlocked, Route{Backend: "cold", Model: "m"}, ReasonBackendUnavailable},
		{"fwd/x", noVllmButPattern, Route{Backend: "fwd", Model: "x"}, ReasonBackendNotAllowed},
		// An alias whose target model the client may not use is invisible: the name resolves as if there were none.
		{"chat", noCD, Route{Backend: "ollama", Model: "a", Alias: "chat"}, ""},
		{"third", noCD, Route{}, ReasonBadModel},
		{"far", noFwdX, Route{}, ReasonBadModel},
	}
	for _, c := range cases {
		got, reason := r.Resolve(c.model, c.access)
		if got != c.want || reason != c.reason {
			t.Errorf("%s: %+v %q, want %+v %q", c.model, got, reason, c.want, c.reason)
		}
	}
	for alias, want := range map[string]bool{"chat": true, "third": true, "far": true} {
		if got := r.Available(r.Aliases[alias]); got != want {
			t.Errorf("Available(%s) = %v, want %v", alias, got, want)
		}
	}
	if r.Available(Target{Backend: "fwd", Model: "y-base"}) {
		t.Error("a forwarding backend's filter doesn't bound what's available")
	}
}

func TestVisible(t *testing.T) {
	reg, cfg := filtered(t)
	r := New(reg, cfg)
	ids := func(a config.Access) []string {
		var out []string
		for _, e := range r.Visible(a) {
			out = append(out, e.ID)
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		access config.Access
		want   []string
	}{
		{"everything", config.Access{}, []string{"chat", "third", "far", "ollama/a", "ollama/b", "ollama/c", "fwd/listed"}},
		{
			"the example: backend A, B, C; client not C, D",
			config.Access{Models: &config.ModelFilter{Exclude: []string{"ollama/c", "ollama/d"}}},
			[]string{"chat", "far", "ollama/a", "ollama/b", "fwd/listed"},
		},
		{
			"an allowlist covers every backend",
			config.Access{Models: &config.ModelFilter{Include: []string{"ollama/*"}}},
			[]string{"chat", "third", "ollama/a", "ollama/b", "ollama/c"},
		},
		{"backends", config.Access{Backends: []string{"fwd"}}, []string{"far", "fwd/listed"}},
		{
			"backends and models",
			config.Access{Backends: []string{"ollama"}, Models: &config.ModelFilter{Exclude: []string{"*/a"}}},
			[]string{"third", "ollama/b", "ollama/c"},
		},
	} {
		if got := ids(tc.access); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	e := r.Visible(config.Access{})
	if !e[0].Alias || e[0].Backend != "ollama" || e[0].Model != "a" || e[0].Info.ID != "a" || e[2].Info.ID != "" || e[3].Alias {
		t.Errorf("entries: %+v", e[:4])
	}
}
