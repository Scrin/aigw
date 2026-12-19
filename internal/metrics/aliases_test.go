package metrics

import (
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/testutil"
)

func aliasConfig(t *testing.T, labels string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
clients:
  - { name: wide, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }
  - { name: narrow, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000bb"], backends: [b] }
metrics: { auth: none` + labels + ` }
backends:
  - { name: a, apis: { openai: { base_url: "http://a.example.com/v1" } } }
  - { name: b, apis: { openai: { base_url: "http://b.example.com/v1" } } }
aliases: [{ name: chat, target: a/m1 }]
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func aliasBounds() Bounds {
	return Bounds{
		Clients: map[string]config.Access{
			"wide": {}, "narrow": {Backends: []string{"b"}},
			"blocked": {Models: &config.ModelFilter{Exclude: []string{"a/m1"}}},
		},
		Backends:      []string{"a", "b"},
		APIs:          []string{"openai_chat_completions", "openai_models", "openai_model"},
		InferenceAPIs: []string{"openai_chat_completions"}, ModelAPIs: []string{"openai_chat_completions", "openai_model"},
		Aliases: []AliasBound{{Name: "chat", Backend: "a", Model: "m1"}},
	}
}

func TestAliasSeriesStartAtZero(t *testing.T) {
	cfg := aliasConfig(t, "")
	m := New(cfg)
	m.Init(aliasBounds())
	m.ConfigLoaded(cfg, nil, time.Now())
	exists := func(name string, labels map[string]string) bool {
		return testutil.MetricValue(m.Registry(), name, labels) >= 0
	}
	// A client that may use the alias's backend: its requests to that backend, through inference endpoints only.
	for _, outcome := range observe.RequestOutcomes {
		if !exists("aigw_requests_total", map[string]string{"aigw_client": "wide", "aigw_backend": "a", "aigw_alias": "chat", "aigw_api": "openai_chat_completions", "outcome": outcome}) {
			t.Errorf("no zero series for chat's %s requests", outcome)
		}
	}
	if exists("aigw_requests_total", map[string]string{"aigw_alias": "chat", "aigw_api": "openai_models"}) ||
		exists("aigw_requests_total", map[string]string{"aigw_alias": "chat", "aigw_backend": "b"}) {
		t.Error("alias series only for its own backend and the inference endpoints")
	}
	if !exists("aigw_inflight_requests", map[string]string{"aigw_client": "wide", "aigw_backend": "a", "aigw_alias": "chat"}) {
		t.Error("no in-flight series for chat")
	}
	for _, reason := range aliasReasons {
		if !exists("aigw_request_rejections_total", map[string]string{"aigw_client": "wide", "aigw_api": "openai_model", "aigw_alias": "chat", "reason": reason}) {
			t.Errorf("no zero series for chat's %s refusals", reason)
		}
	}
	// A client that may not use it, its backend or its model, never resolves it: the alias is invisible to that
	// client, so it has no series.
	for _, c := range []string{"narrow", "blocked"} {
		if exists("aigw_request_rejections_total", map[string]string{"aigw_client": c, "aigw_alias": "chat"}) ||
			exists("aigw_requests_total", map[string]string{"aigw_client": c, "aigw_alias": "chat"}) {
			t.Errorf("%s has alias series", c)
		}
	}
	if !exists("aigw_requests_total", map[string]string{"aigw_client": "blocked", "aigw_backend": "a", "aigw_alias": "", "outcome": "ok"}) {
		t.Error("a client's model restriction took its backend's series")
	}
	if exists("aigw_request_rejections_total", map[string]string{"aigw_alias": "chat", "reason": "bad_model"}) {
		t.Error("bad_model happens before an alias is known")
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_alias_target_available", map[string]string{"aigw_alias": "chat", "aigw_backend": "a"}); v != 0 {
		t.Errorf("availability starts at 0: %v", v)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_alias_info", map[string]string{"aigw_alias": "chat", "aigw_backend": "a", "gen_ai_request_model": "m1"}); v != 1 {
		t.Errorf("aigw_alias_info: %v", v)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_config_aliases", nil); v != 1 {
		t.Errorf("aigw_config_aliases: %v", v)
	}
}

func TestAliasLabelSwitch(t *testing.T) {
	cfg := aliasConfig(t, ", labels: { alias: false, model: false }")
	m := New(cfg)
	m.Init(aliasBounds())
	m.ConfigLoaded(cfg, nil, time.Now())
	m.RequestStarted("wide", "a", "chat")
	m.RequestFinished("wide", "a", "openai_chat_completions", "ok", "chat")
	m.RequestRejected("wide", "openai_chat_completions", "unknown_model", "chat")
	m.Inference(observe.Inference{Labels: observe.GenAILabels{Operation: "chat", Model: "m1", Client: "wide", Backend: "a", API: "openai_chat_completions", Alias: "chat"}})
	m.AliasTarget("chat", "a", true)
	for _, name := range []string{"aigw_requests_total", "aigw_request_rejections_total", "aigw_inflight_requests", "gen_ai_client_inference_duration_seconds"} {
		if v := testutil.MetricValue(m.Registry(), name, map[string]string{"aigw_alias": "chat"}); v != -1 {
			t.Errorf("%s carries the alias with the label off", name)
		}
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_requests_total", map[string]string{"aigw_alias": "", "outcome": "ok", "aigw_backend": "a", "aigw_client": "wide"}); v != 1 {
		t.Errorf("the request still counts, without the alias: %v", v)
	}
	// The per-alias metrics keep the name: they have one series per alias by nature.
	if v := testutil.MetricValue(m.Registry(), "aigw_alias_target_available", map[string]string{"aigw_alias": "chat"}); v != 1 {
		t.Errorf("aigw_alias_target_available: %v", v)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_alias_info", map[string]string{"aigw_alias": "chat", "gen_ai_request_model": "m1"}); v != 1 {
		t.Errorf("aigw_alias_info keeps its model with metrics.labels.model off: %v", v)
	}
}
