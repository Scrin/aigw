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
	onlyOllama := func(b string) bool { return b == "ollama" }
	cases := []struct {
		model   string
		allowed func(string) bool
		want    Route
		reason  string
	}{
		{"ollama/gemma4:e2b", nil, Route{Backend: "ollama", Model: "gemma4:e2b"}, ""},
		{"vllm/Qwen/Qwen3-8B", nil, Route{Backend: "vllm", Model: "Qwen/Qwen3-8B"}, ""},
		{"gemma4:e2b", nil, Route{}, ReasonBadModel},
		{"/x", nil, Route{}, ReasonBadModel},
		{"ollama/", nil, Route{}, ReasonBadModel},
		{"nope/m", nil, Route{}, ReasonUnknownBackend},
		{"vllm/Qwen/Qwen3-8B", onlyOllama, Route{}, ReasonBackendNotAllowed},
		{"cold/m", onlyOllama, Route{}, ReasonBackendNotAllowed}, // a refused backend never reveals its readiness
		{"cold/m", nil, Route{}, ReasonBackendUnavailable},
		{"ollama/other", nil, Route{}, ReasonUnknownModel},
		{"static/m1", nil, Route{Backend: "static", Model: "m1"}, ""},
		{"static/elsewhere", nil, Route{Backend: "static", Model: "elsewhere", Forwarded: true}, ""},
	}
	for _, c := range cases {
		got, reason := r.Resolve(c.model, c.allowed)
		if got != c.want || reason != c.reason {
			t.Errorf("%s: %+v %q, want %+v %q", c.model, got, reason, c.want, c.reason)
		}
	}
}

func TestDefaultBackend(t *testing.T) {
	r := &Router{States: states(t), Default: "ollama"}
	if got, reason := r.Resolve("gemma4:e2b", nil); reason != "" || got.Backend != "ollama" || got.Model != "gemma4:e2b" {
		t.Errorf("%+v %q", got, reason)
	}
	if got, reason := r.Resolve("vllm/Qwen/Qwen3-8B", nil); reason != "" || got.Backend != "vllm" {
		t.Errorf("prefixed names still route by prefix: %+v %q", got, reason)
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
