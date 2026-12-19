package router

import (
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/config"
)

func states(t *testing.T) *backend.Registry {
	t.Helper()
	cfg, err := config.Parse([]byte(`
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
  - name: ollama
    apis: { openai: { base_url: "http://o.example.com/v1" } }
  - name: vllm
    apis: { openai: { base_url: "http://v.example.com/v1" } }
  - name: cold
    apis: { openai: { base_url: "http://c.example.com/v1" } }
  - name: static
    apis: { openai: { base_url: "http://s.example.com/v1" } }
    discovery: { enabled: false, models: [m1], unknown_models: forward }
`))
	if err != nil {
		t.Fatal(err)
	}
	reg := backend.NewRegistry(cfg)
	reg.Update("ollama", []api.ModelInfo{{ID: "gemma4:e2b"}}, true, time.Now())
	reg.Update("vllm", []api.ModelInfo{{ID: "Qwen/Qwen3-8B"}}, true, time.Now())
	return reg
}

func TestResolve(t *testing.T) {
	r := &Router{States: states(t)}
	onlyOllama := config.Access{Backends: []string{"ollama"}}
	cases := []struct {
		model  string
		access config.Access
		want   Route
		reason string
	}{
		{"ollama/gemma4:e2b", config.Access{}, Route{Backend: "ollama", Model: "gemma4:e2b"}, ""},
		{"vllm/Qwen/Qwen3-8B", config.Access{}, Route{Backend: "vllm", Model: "Qwen/Qwen3-8B"}, ""},
		{"gemma4:e2b", config.Access{}, Route{}, ReasonBadModel},
		{"/x", config.Access{}, Route{}, ReasonBadModel},
		{"ollama/", config.Access{}, Route{}, ReasonBadModel},
		{"nope/m", config.Access{}, Route{}, ReasonUnknownBackend},
		// A refused route still names the backend and model it resolved to, for observability.
		{"vllm/Qwen/Qwen3-8B", onlyOllama, Route{Backend: "vllm", Model: "Qwen/Qwen3-8B"}, ReasonBackendNotAllowed},
		{"cold/m", onlyOllama, Route{Backend: "cold", Model: "m"}, ReasonBackendNotAllowed}, // a refused backend never reveals its readiness
		{"cold/m", config.Access{}, Route{Backend: "cold", Model: "m"}, ReasonBackendUnavailable},
		{"ollama/other", config.Access{}, Route{Backend: "ollama", Model: "other"}, ReasonUnknownModel},
		{"static/m1", config.Access{}, Route{Backend: "static", Model: "m1"}, ""},
		{"static/elsewhere", config.Access{}, Route{Backend: "static", Model: "elsewhere", Forwarded: true}, ""},
	}
	for _, c := range cases {
		got, reason := r.Resolve(c.model, c.access)
		if got != c.want || reason != c.reason {
			t.Errorf("%s: %+v %q, want %+v %q", c.model, got, reason, c.want, c.reason)
		}
	}
}

func TestDefaultBackend(t *testing.T) {
	r := &Router{States: states(t), Default: "ollama"}
	if got, reason := r.Resolve("gemma4:e2b", config.Access{}); reason != "" || got.Backend != "ollama" || got.Model != "gemma4:e2b" {
		t.Errorf("%+v %q", got, reason)
	}
	if got, reason := r.Resolve("vllm/Qwen/Qwen3-8B", config.Access{}); reason != "" || got.Backend != "vllm" {
		t.Errorf("prefixed names still route by prefix: %+v %q", got, reason)
	}
}

func TestRouteID(t *testing.T) {
	r := &Router{States: states(t), Default: "ollama"}
	for model, want := range map[string]string{
		"ollama/gemma4:e2b":  "ollama/gemma4:e2b",
		"gemma4:e2b":         "ollama/gemma4:e2b", // the default backend's prefix is recorded too
		"vllm/Qwen/Qwen3-8B": "vllm/Qwen/Qwen3-8B",
		"ollama/other":       "ollama/other", // refused, but resolved
		"nope/m":             "",             // didn't resolve to a backend
	} {
		if got, _ := r.Resolve(model, config.Access{}); got.ID() != want {
			t.Errorf("%s: ID %q, want %q", model, got.ID(), want)
		}
	}
}

func TestAliases(t *testing.T) {
	r := &Router{States: states(t), Default: "ollama", Aliases: Targets([]config.Alias{
		{Name: "chat", Target: "ollama/gemma4:e2b"},
		{Name: "gemma4:e2b", Target: "vllm/Qwen/Qwen3-8B"}, // wins over the default backend's model of that name
		{Name: "openai/gpt-4o", Target: "vllm/Qwen/Qwen3-8B"},
		{Name: "missing", Target: "ollama/gone"},
		{Name: "coldalias", Target: "cold/m"},
		{Name: "fwd", Target: "static/elsewhere"},
	})}
	onlyOllama := config.Access{Backends: []string{"ollama"}}
	cases := []struct {
		model  string
		access config.Access
		want   Route
		reason string
	}{
		{"chat", config.Access{}, Route{Backend: "ollama", Model: "gemma4:e2b", Alias: "chat"}, ""},
		{"gemma4:e2b", config.Access{}, Route{Backend: "vllm", Model: "Qwen/Qwen3-8B", Alias: "gemma4:e2b"}, ""},
		{"openai/gpt-4o", config.Access{}, Route{Backend: "vllm", Model: "Qwen/Qwen3-8B", Alias: "openai/gpt-4o"}, ""},
		{"ollama/gemma4:e2b", config.Access{}, Route{Backend: "ollama", Model: "gemma4:e2b"}, ""}, // the target by its own name
		// An alias whose target the client may not use is invisible to it: the name resolves as if there were none.
		{"openai/gpt-4o", onlyOllama, Route{}, ReasonUnknownBackend},
		{"coldalias", onlyOllama, Route{Backend: "ollama", Model: "coldalias"}, ReasonUnknownModel}, // the default backend's
		{"coldalias", config.Access{}, Route{Backend: "cold", Model: "m", Alias: "coldalias"}, ReasonBackendUnavailable},
		{"missing", config.Access{}, Route{Backend: "ollama", Model: "gone", Alias: "missing"}, ReasonUnknownModel},
		{"fwd", config.Access{}, Route{Backend: "static", Model: "elsewhere", Forwarded: true, Alias: "fwd"}, ""},
		{"Chat", config.Access{}, Route{Backend: "ollama", Model: "Chat"}, ReasonUnknownModel}, // case-sensitive, like model IDs
	}
	for _, c := range cases {
		got, reason := r.Resolve(c.model, c.access)
		if got != c.want || reason != c.reason {
			t.Errorf("%s: %+v %q, want %+v %q", c.model, got, reason, c.want, c.reason)
		}
	}
	for alias, want := range map[string]bool{"chat": true, "missing": false, "coldalias": false, "fwd": true} {
		if got := r.Available(r.Aliases[alias]); got != want {
			t.Errorf("Available(%s) = %v, want %v", alias, got, want)
		}
	}
}

func FuzzSplit(f *testing.F) {
	f.Add("ollama/gemma4:e2b")
	f.Add("vllm/org/model")
	f.Add("/")
	f.Fuzz(func(t *testing.T, s string) {
		r := &Router{Default: "d"}
		b, m, ok := r.Split(s)
		if ok && (b == "" || m == "") {
			t.Errorf("%q split into %q %q", s, b, m)
		}
	})
}
