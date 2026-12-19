package webapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
)

const modelsConfig = `
clients: [{ name: laptop, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
  - { name: ollama, apis: { openai: { base_url: "http://ollama.example.com/v1" } } }
  - { name: vllm, apis: { openai: { base_url: "http://vllm.example.com/v1" } }, discovery: { unknown_models: forward } }
  - { name: cold, apis: { openai: { base_url: "http://cold.example.com/v1" } } }
aliases: [{ name: chat, target: ollama/gemma4 }]
store: { driver: sqlite, sqlite: { path: /tmp/unused.db }, clients: { enabled: true } }
ui:
  enabled: true
  auth:
    users:
      - { name: vera, basic: { username: vera, password_hash: "$PW" }, bearer_token_hashes: ["%VERA"] }
      - { name: ada, basic: { username: ada, password_hash: "$PW" }, bearer_token_hashes: ["%ADA"], role: admin }
`

func newModelsFixture(t *testing.T) *adminFixture {
	t.Helper()
	f := newAdminFixtureFrom(t, modelsConfig)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	f.reg.Update("ollama", []api.ModelInfo{{ID: "gemma4"}, {ID: "gemma4-base"}, {ID: "llama3"}}, true, now)
	f.reg.Update("vllm", []api.ModelInfo{{ID: "qwen3"}, {ID: "qwen3-base"}}, true, now)
	return f
}

func TestClientModels(t *testing.T) {
	f := newModelsFixture(t)
	code, body, _ := f.as("ada", "POST", "/api/clients", `{"name":"ci","models":{"include":["ollama/*"],"exclude":["*/*-base"]},"token":{"token":"aigw_ci"}}`)
	if code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	var c clientJSON
	_ = json.Unmarshal([]byte(body), &c)
	if c.Models == nil || !slices.Equal(c.Models.Include, []string{"ollama/*"}) || !slices.Equal(c.Models.Exclude, []string{"*/*-base"}) {
		t.Errorf("created %+v", c.Models)
	}
	// Another field's change keeps the models; null takes them away.
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":1,"description":"x"}`)
	if code != 200 || !strings.Contains(body, `"models":{"include":["ollama/*"]`) {
		t.Errorf("an update of another field: %d %s", code, body)
	}
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":2,"models":null}`)
	if code != 200 || strings.Contains(body, `"models"`) {
		t.Errorf("taking the models away: %d %s", code, body)
	}
	for in, want := range map[string]string{
		`{"include":[]}`:          "models.include: has no entries, which would allow every model",
		`{}`:                      "models: has no include or exclude patterns",
		`{"exclude":["olama/x"]}`: `models.exclude[0]: no backend is named \"olama\"`,
		`{"exclude":["gemma"]}`:   `models.exclude[0]: \"gemma\" doesn't name a backend and a model`,
		`[]`:                      `models: {\"include\": [...], \"exclude\": [...]}`,
		`"ollama/*"`:              `models: {\"include\": [...], \"exclude\": [...]}`,
		`{"include":["a"],"x":1}`: `models: {\"include\": [...], \"exclude\": [...]}`,
		`{"include":"ollama/*"}`:  `models: {\"include\": [...], \"exclude\": [...]}`,
	} {
		code, body, _ := f.as("ada", "PATCH", "/api/clients/ci", `{"revision":3,"models":`+in+`}`)
		if code != 400 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s, want %s", in, code, body, want)
		}
	}
	// The live list a viewer sees carries the restriction too.
	code, body, _ = f.as("vera", "GET", "/api/clients", "")
	if code != 200 || strings.Contains(body, `"include"`) {
		t.Errorf("the list after the models were taken away: %d %s", code, body)
	}
}

type previewAnswer struct {
	Visible []struct {
		ID    string `json:"id"`
		Alias bool   `json:"alias"`
	} `json:"visible"`
	Backends []struct {
		Name     string `json:"name"`
		MayUse   bool   `json:"may_use"`
		Ready    bool   `json:"ready"`
		Forwards bool   `json:"forwards"`
		Listed   int    `json:"listed"`
		Allowed  int    `json:"allowed"`
	} `json:"backends"`
	Patterns []struct {
		List     string `json:"list"`
		Pattern  string `json:"pattern"`
		Matches  *int   `json:"matches"`
		Inactive bool   `json:"inactive"`
		Forwards bool   `json:"forwards"`
	} `json:"patterns"`
}

func (f *adminFixture) preview(user, draft string) (int, previewAnswer, string) {
	f.t.Helper()
	code, body, _ := f.as(user, "POST", "/api/clients/preview-models", draft)
	var a previewAnswer
	if code == 200 {
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			f.t.Fatal(err)
		}
	}
	return code, a, body
}

func TestPreviewModels(t *testing.T) {
	f := newModelsFixture(t)
	code, a, body := f.preview("ada", `{"backends":null,"models":{"exclude":["ollama/gemma4-base","ollama/gemma4:e2"]}}`)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var ids []string
	for _, v := range a.Visible {
		ids = append(ids, v.ID)
	}
	if !slices.Equal(ids, []string{"chat", "ollama/gemma4", "ollama/llama3", "vllm/qwen3", "vllm/qwen3-base"}) || !a.Visible[0].Alias || a.Visible[1].Alias {
		t.Errorf("visible: %+v", a.Visible)
	}
	if len(a.Backends) != 3 || a.Backends[0].Listed != 3 || a.Backends[0].Allowed != 2 || !a.Backends[1].Forwards || a.Backends[1].Allowed != 2 ||
		a.Backends[2].Ready || !a.Backends[0].MayUse {
		t.Errorf("backends: %+v", a.Backends)
	}
	// A pattern that matches nothing is how a typo in a model's name shows.
	if len(a.Patterns) != 2 || *a.Patterns[0].Matches != 1 || *a.Patterns[1].Matches != 0 || a.Patterns[1].List != "exclude" {
		t.Errorf("patterns: %s", body)
	}

	// R4: a pattern for a backend the draft's backends leave out is inactive, and still counts what it would match.
	_, a, body = f.preview("ada", `{"backends":["ollama"],"models":{"include":["ollama/*","vllm/qwen3"]}}`)
	if len(a.Visible) != 4 || a.Backends[1].MayUse || a.Backends[1].Allowed != 0 || a.Patterns[0].Inactive || !a.Patterns[1].Inactive || *a.Patterns[1].Matches != 1 {
		t.Errorf("inactive: %s", body)
	}
	// A backend not yet discovered can't be counted.
	_, a, body = f.preview("ada", `{"models":{"exclude":["cold/m","*/llama*","vllm/*"]}}`)
	if a.Patterns[0].Matches != nil || a.Patterns[1].Matches != nil || *a.Patterns[2].Matches != 2 {
		t.Errorf("not discovered: %s", body)
	}
	// A pattern naming a forwarding backend may match a name it doesn't list.
	if a.Patterns[0].Forwards || !a.Patterns[1].Forwards || !a.Patterns[2].Forwards {
		t.Errorf("forwards: %s", body)
	}
	// No restriction: everything, no patterns.
	if _, a, body = f.preview("ada", `{}`); len(a.Visible) != 6 || a.Patterns == nil || len(a.Patterns) != 0 {
		t.Errorf("no restriction: %s", body)
	}

	// A draft a save would refuse gets the same answer.
	_, saved, _ := f.as("ada", "POST", "/api/clients", `{"name":"x","models":{"exclude":["olama/x"]},"token":{"token":"aigw_x"}}`)
	code, _, previewed := f.preview("ada", `{"models":{"exclude":["olama/x"]}}`)
	if code != 400 || saved != previewed {
		t.Errorf("an invalid draft: %d\n%s\n%s", code, previewed, saved)
	}
	for _, draft := range []string{`{"backends":[]}`, `{"models":[]}`, `{"name":"x"}`, `not json`} {
		if code, _, body := f.preview("ada", draft); code != 400 {
			t.Errorf("%s: %d %s", draft, code, body)
		}
	}
	if code, _, _ := f.preview("vera", `{}`); code != 403 {
		t.Errorf("a viewer's preview: %d", code)
	}
	// It reads nothing from the store, so it works while the store is down.
	f.down.Store(true)
	if code, _, body := f.preview("ada", `{}`); code != 200 {
		t.Errorf("while the store is down: %d %s", code, body)
	}
	if f.obs.count("models_preview/ok") != 5 || f.obs.count("models_preview/invalid") != 5 || f.obs.count("models_preview/forbidden") != 1 {
		t.Errorf("counted: %v", f.obs.seen)
	}
}
