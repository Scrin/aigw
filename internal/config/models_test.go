package config

import (
	"strings"
	"testing"
)

// twoBackends is minimal with a second backend, for patterns that name one or the other.
const twoBackends = minimal + `  - name: vllm
    apis: { openai: { base_url: "http://vllm.example.com/v1" } }
`

func TestModelFilterAllows(t *testing.T) {
	for _, tc := range []struct {
		name           string
		f              *ModelFilter
		backend, model string
		want           bool
	}{
		{"no filter", nil, "ollama", "a", true},
		{"exact include", &ModelFilter{Include: []string{"ollama/a"}}, "ollama", "a", true},
		{"include leaves out", &ModelFilter{Include: []string{"ollama/a"}}, "ollama", "b", false},
		{"include names another backend", &ModelFilter{Include: []string{"ollama/a"}}, "vllm", "a", false},
		{"exact exclude", &ModelFilter{Exclude: []string{"ollama/a"}}, "ollama", "a", false},
		{"exclude on another backend", &ModelFilter{Exclude: []string{"ollama/a"}}, "vllm", "a", true},
		{"model glob", &ModelFilter{Include: []string{"ollama/gemma*"}}, "ollama", "gemma4:e2b", true},
		{"backend glob", &ModelFilter{Exclude: []string{"*/llama*"}}, "vllm", "llama3", false},
		{"backend glob, other model", &ModelFilter{Exclude: []string{"*/llama*"}}, "vllm", "qwen3", true},
		{"a model ID with '/', trailing *", &ModelFilter{Include: []string{"openrouter/openai/*"}}, "openrouter", "openai/gpt-4o", true},
		{"a model ID with '/', exact", &ModelFilter{Include: []string{"vllm/Qwen/Qwen3-8B"}}, "vllm", "Qwen/Qwen3-8B", true},
		{"'*' doesn't cross '/' inside", &ModelFilter{Include: []string{"*/gpt-4o"}}, "openrouter", "openai/gpt-4o", false},
		{"include then exclude", &ModelFilter{Include: []string{"ollama/gemma*"}, Exclude: []string{"ollama/*-base"}}, "ollama", "gemma4-base", false},
		{"include then exclude, kept", &ModelFilter{Include: []string{"ollama/gemma*"}, Exclude: []string{"ollama/*-base"}}, "ollama", "gemma4", true},
		{"a pattern without a backend matches nothing", &ModelFilter{Exclude: []string{"a"}}, "ollama", "a", true},
	} {
		if got := tc.f.Allows(tc.backend, tc.model); got != tc.want {
			t.Errorf("%s: Allows(%s, %s) = %v", tc.name, tc.backend, tc.model, got)
		}
	}
}

func TestAccess(t *testing.T) {
	var all Access
	if !all.Allows("any", "thing") {
		t.Error("the zero Access refuses")
	}
	a := Access{Backends: []string{"ollama"}, Models: &ModelFilter{Exclude: []string{"vllm/m", "ollama/c"}}}
	for _, tc := range []struct {
		backend, model         string
		backendOK, modelOK, ok bool
	}{
		{"ollama", "a", true, true, true},
		{"ollama", "c", true, false, false},
		// A pattern for a backend the client may not use: the backend is refused, the pattern still says what it says.
		{"vllm", "m", false, false, false},
		{"vllm", "n", false, true, false},
	} {
		if a.AllowsBackend(tc.backend) != tc.backendOK || a.AllowsModel(tc.backend, tc.model) != tc.modelOK || a.Allows(tc.backend, tc.model) != tc.ok {
			t.Errorf("%s/%s: backend %v, model %v, both %v", tc.backend, tc.model,
				a.AllowsBackend(tc.backend), a.AllowsModel(tc.backend, tc.model), a.Allows(tc.backend, tc.model))
		}
	}
	cfg := mustParse(t, twoBackends)
	cl := Client{Backends: []string{"ollama"}, Models: &ModelFilter{Include: []string{"ollama/a"}}}
	if acc := cfg.ClientSettings(&cl).Access(); !acc.Allows("ollama", "a") || acc.Allows("ollama", "b") || acc.Allows("vllm", "a") {
		t.Errorf("a client's settings' access: %+v", acc)
	}
}

// clientWith is twoBackends with its client's extra lines.
func clientWith(lines string) string {
	return strings.Replace(twoBackends, "\nmetrics:", "\n"+lines+"\nmetrics:", 1)
}

func TestClientModelsValid(t *testing.T) {
	cfg := mustParse(t, clientWith(`    models: { include: ["ollama/gemma*", "*/qwen3*"], exclude: ["ollama/*-base"] }`))
	m := cfg.Clients[0].Models
	if m == nil || len(m.Include) != 2 || len(m.Exclude) != 1 {
		t.Fatalf("models: %+v", m)
	}
	if s, _ := cfg.FileClientSet().Settings("laptop"); s.Models != m {
		t.Error("the client's settings don't carry its models")
	}
	if mustParse(t, minimal).Clients[0].Models != nil {
		t.Error("a client without models has a filter")
	}
	// R4: a pattern for a backend the client may not use is accepted; it applies once the backend is allowed again.
	mustParse(t, clientWith("    backends: [ollama]\n    models: { exclude: [vllm/m1] }"))
	// An exclude list alone, and an empty exclude beside an include, say something.
	mustParse(t, clientWith("    models: { exclude: [ollama/a] }"))
	mustParse(t, clientWith("    models: { include: [ollama/a], exclude: [] }"))
}

func TestClientModelsInvalid(t *testing.T) {
	for lines, want := range map[string]string{
		"    models: { include: [] }":                      "clients[laptop].models.include: has no entries, which would allow every model",
		"    models: {}":                                   "clients[laptop].models: has no include or exclude patterns",
		"    models: { exclude: [] }":                      "clients[laptop].models: has no include or exclude patterns",
		"    models: { exclude: [gemma*] }":                `clients[laptop].models.exclude[0]: "gemma*" doesn't name a backend and a model`,
		"    models: { exclude: [ollama/] }":               `"ollama/" doesn't name a backend and a model`,
		"    models: { exclude: [/x] }":                    `"/x" doesn't name a backend and a model`,
		"    models: { include: [ollama/a, 'ollama/[x'] }": `clients[laptop].models.include[1]: "ollama/[x" isn't a valid glob`,
		"    models: { exclude: ['[x/a'] }":                `"[x/a" isn't a valid glob`,
		"    models: { exclude: [olama/a] }":               `clients[laptop].models.exclude[0]: no backend is named "olama"`,
		"    models: { exclude: [x] }\n    unknown: 1":     "field unknown not found",
	} {
		if msg := parseErr(t, clientWith(lines)); !strings.Contains(msg, want) {
			t.Errorf("%s:\n  got  %s\n  want %s", lines, msg, want)
		}
	}
}

// TestEmptyRestrictions: a restriction's key with no entries, as when every entry is commented out, would read as no
// restriction at all.
func TestEmptyRestrictions(t *testing.T) {
	for lines, want := range map[string]string{
		"    models:": "clients[laptop].models: has no entries, which would allow every model",
		"    models:\n      # include: [ollama/a]":               "clients[laptop].models: has no entries",
		"    models:\n      include:\n        # - ollama/a":      "clients[laptop].models.include: has no entries, which would allow every model",
		"    models:\n      include:\n      exclude: [ollama/b]": "clients[laptop].models.include: has no entries",
		"    backends:": "clients[laptop].backends: has no entries, which would allow every backend",
	} {
		if msg := parseErr(t, clientWith(lines)); !strings.Contains(msg, want) {
			t.Errorf("%q:\n  got  %s\n  want %s", lines, msg, want)
		}
	}
	for extra, want := range map[string]string{
		"    discovery:\n      include:\n": "backends[ollama].discovery.include: has no entries, which would allow every model",
		"    discovery: { include: [] }\n": "backends[ollama].discovery.include: has no entries, which would allow every model",
	} {
		if msg := parseErr(t, minimal+extra); !strings.Contains(msg, want) {
			t.Errorf("%q:\n  got  %s\n  want %s", extra, msg, want)
		}
	}
	// An exclude list with no entries blocks nothing, which is what it says.
	mustParse(t, minimal+"    discovery: { exclude: [] }\n")
}

func TestStaticListAndFilter(t *testing.T) {
	static := minimal + "    discovery: { enabled: false, models: [m1, m2, m3-base], exclude: ['*-base'] }\n"
	if msg := parseErr(t, static); !strings.Contains(msg, `backends[ollama].discovery.models[2]: "m3-base" is left out by include/exclude: drop it from one of them`) {
		t.Error(msg)
	}
	mustParse(t, minimal+"    discovery: { enabled: false, models: [m1, m2], include: ['m*'] }\n")
	// A filter on a static backend that forwards still bounds what it forwards.
	mustParse(t, minimal+"    discovery: { enabled: false, unknown_models: forward, exclude: ['*-base'] }\n")
}

func TestCheckStoreClientModels(t *testing.T) {
	cfg := mustParse(t, twoBackends)
	hash := []string{"sha256:" + strings.Repeat("ab", 32)}
	for _, tc := range []struct {
		m    *ModelFilter
		want string
	}{
		{&ModelFilter{Include: []string{"ollama/a"}, Exclude: []string{"*/b"}}, ""},
		{&ModelFilter{Include: []string{}}, "models.include: has no entries"},
		{&ModelFilter{}, "models: has no include or exclude patterns"},
		{&ModelFilter{Exclude: []string{"nowhere/a"}}, `models.exclude[0]: no backend is named "nowhere"`},
		{&ModelFilter{Exclude: []string{"a"}}, `models.exclude[0]: "a" doesn't name a backend and a model`},
	} {
		c := Client{Name: "c", BearerTokenHashes: hash, Backends: []string{"ollama"}, Models: tc.m}
		err := cfg.CheckStoreClient(&c)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%+v: %v", tc.m, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%+v: %v, want %q", tc.m, err, tc.want)
		}
	}
}

func TestEffectiveModels(t *testing.T) {
	raw := strings.Replace(twoBackends, "\nmetrics:", `
  - name: no-gemma
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000cc"]
    models: { exclude: ["*/gemma*"] }
metrics:`, 1) + `aliases:
  - { name: chat, target: ollama/gemma4:e2b }
  - { name: big, target: vllm/qwen3 }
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
		"aliases[chat].effective.clients":  {Value: "laptop", Source: FromDerived},
		"aliases[big].effective.clients":   {Value: "laptop, no-gemma", Source: FromDerived},
		"clients[no-gemma].models.exclude": {Value: "- '*/gemma*'", Source: FromConfig},
		"clients[laptop].models":           {Value: "(every model)", Source: FromDefault},
	} {
		if l := got[key]; l.Value != want.Value || l.Source != want.Source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, want.Value, want.Source)
		}
	}
	none := strings.Replace(raw, "  - name: laptop\n    bearer_token_hashes: [\"sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa\"]\n", "", 1)
	cfg = mustParse(t, none)
	lines, _ = Effective(cfg, []byte(none))
	for _, l := range lines {
		if l.Key == "aliases[chat].effective.clients" && l.Value != "(none: no client may use backend ollama or this model on it)" {
			t.Errorf("an alias no client may use: %q", l.Value)
		}
	}
}
