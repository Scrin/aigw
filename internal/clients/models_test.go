package clients

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
)

func TestModels(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	in := Input{Set: []string{"models"}, Models: &config.ModelFilter{Include: []string{"ollama/gemma*"}, Exclude: []string{"*/-base"}}}
	e, err := f.dir.Create(ctx, admin, "agent", in, &TokenInput{Token: "aigw_agent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.Kept.ModelsInclude, []string{"ollama/gemma*"}) || e.Client.Models == nil || e.Client.Models.Exclude[0] != "*/-base" {
		t.Errorf("created %+v", e)
	}
	if cs, _ := f.dir.Set().Settings("agent"); cs.Access().Allows("ollama", "llama3") || !cs.Access().Allows("ollama", "gemma4") {
		t.Errorf("the restriction isn't in force: %+v", cs.Models)
	}
	// Another field's change leaves the models as they are; null (nil) takes the restriction away.
	e, err = f.dir.Update(ctx, admin, "agent", 1, Input{Set: []string{"description"}, Description: "x"})
	if err != nil || e.Client.Models == nil {
		t.Fatalf("an update of another field: %+v %v", e.Client.Models, err)
	}
	e, err = f.dir.Update(ctx, admin, "agent", 2, Input{Set: []string{"models"}})
	if err != nil || e.Client.Models != nil || e.Kept.ModelsInclude != nil || e.Kept.ModelsExclude != nil {
		t.Fatalf("taking the restriction away: %+v %v", e.Kept, err)
	}
	if cs, _ := f.dir.Set().Settings("agent"); cs.Models != nil {
		t.Error("the restriction is still in force")
	}
	// R4: a pattern for a backend the client may not use is accepted.
	if _, err := f.dir.Update(ctx, admin, "agent", 3, Input{
		Set: []string{"backends", "models"}, Backends: []string{"ollama"},
		Models: &config.ModelFilter{Exclude: []string{"vllm/m1"}},
	}); err != nil {
		t.Errorf("a pattern for a backend taken away: %v", err)
	}
	got, _ := f.dir.Audit(ctx, store.AuditQuery{Limit: 1})
	var detail audit
	_ = json.Unmarshal([]byte(got[0].Detail), &detail)
	if !slices.Equal(detail.Fields, []string{"backends", "models"}) || strings.Contains(got[0].Detail, "vllm/m1") {
		t.Errorf("the audit names the fields, not the patterns: %s", got[0].Detail)
	}
}

func TestModelRefusals(t *testing.T) {
	ctx := context.Background()
	cfg := parse(t, strings.Replace(fileConfig, "max_tokens: 2 }", "max_tokens: 2, max_model_patterns: 3, max_description: 20 }", 1))
	f := newFixture(t, cfg, memory.New())
	for _, tc := range []struct {
		m    *config.ModelFilter
		want string
	}{
		{&config.ModelFilter{Include: []string{"ollama/a", "ollama/b"}, Exclude: []string{"ollama/c", "ollama/d"}}, "models: a client may have at most 3 patterns (store.clients.max_model_patterns); this has 4"},
		{&config.ModelFilter{Exclude: []string{"ollama/" + strings.Repeat("x", 20)}}, "models: a pattern is longer than store.clients.max_description (20 characters)"},
		{&config.ModelFilter{Include: []string{}}, "models.include: has no entries"},
		{&config.ModelFilter{}, "models: has no include or exclude patterns"},
		{&config.ModelFilter{Exclude: []string{"olama/a"}}, `models.exclude[0]: no backend is named "olama"`},
		{&config.ModelFilter{Exclude: []string{"gemma"}}, `models.exclude[0]: "gemma" doesn't name a backend and a model`},
	} {
		_, err := f.dir.Create(ctx, admin, "agent", Input{Set: []string{"models"}, Models: tc.m}, &TokenInput{Token: "aigw_agent"}, nil)
		if kind(err) != KindInvalid || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.m, err, tc.want)
		}
		// The preview's check refuses the same, in the same words.
		if err2 := f.dir.CheckRestriction(nil, tc.m); kind(err2) != KindInvalid || err2.Error() != err.Error() {
			t.Errorf("%+v: the preview says %v, a save %v", tc.m, err2, err)
		}
	}
	if err := f.dir.CheckRestriction([]string{"ollama"}, &config.ModelFilter{Include: []string{"*/a"}}); err != nil {
		t.Errorf("a valid draft: %v", err)
	}
	if err := f.dir.CheckRestriction([]string{}, nil); kind(err) != KindInvalid || !strings.Contains(err.Error(), "backends: an empty list") {
		t.Errorf("a draft with no backends: %v", err)
	}
}

// TestModelPatternForRemovedBackend (R7): a client whose pattern names a backend the file no longer has is held back,
// as one whose backends name it is.
func TestModelPatternForRemovedBackend(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	f := newFixture(t, parse(t, fileConfig), mem)
	if _, err := f.dir.Create(ctx, admin, "dev", Input{Set: []string{"models"}, Models: &config.ModelFilter{Exclude: []string{"vllm/m1"}}},
		&TokenInput{Token: "aigw_dev"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = f.st.Close()
	cfg2 := parse(t, strings.Replace(fileConfig, `  - { name: vllm, apis: { openai: { base_url: "http://vllm.example.com/v1" } } }
`, "", 1))
	g := newFixture(t, cfg2, mem)
	e := g.dir.entry("dev")
	if e.HeldBack != HeldInvalid || !strings.Contains(e.Why, `models.exclude[0]: no backend is named "vllm"`) {
		t.Errorf("dev: %+v", e)
	}
	if _, ok := g.dir.Set().Settings("dev"); ok {
		t.Error("a held-back client is in force")
	}
}

func TestExportModels(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	_, _ = f.dir.Create(ctx, admin, "agent", Input{Set: []string{"models"}, Models: &config.ModelFilter{Include: []string{"ollama/gemma*"}, Exclude: []string{"*/*-base"}}},
		&TokenInput{Token: "aigw_agent"}, nil)
	y, err := f.dir.Export(ctx, admin, "agent")
	if err != nil {
		t.Fatal(err)
	}
	cfg := parse(t, "clients:\n"+indent(y)+fileConfigWithoutClients)
	m := cfg.Clients[0].Models
	if m == nil || !slices.Equal(m.Include, []string{"ollama/gemma*"}) || !slices.Equal(m.Exclude, []string{"*/*-base"}) ||
		cfg.Clients[0].BearerTokenHashes[0] != auth.HashToken("aigw_agent") {
		t.Errorf("the export didn't parse back: %+v\n%s", m, y)
	}
	_, _ = f.dir.Create(ctx, admin, "plain", Input{}, &TokenInput{Token: "aigw_plain"}, nil)
	if y, _ := f.dir.Export(ctx, admin, "plain"); strings.Contains(y, "models") {
		t.Errorf("a client without a restriction exports one:\n%s", y)
	}
}
