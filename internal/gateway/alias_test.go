package gateway

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"

	"github.com/Scrin/aigw/internal/testutil"
)

// observed is everything one request left behind: the response, its spans' attributes by span name, its log line,
// its events' attributes by event name, and the metric series it changed.
type observed struct {
	status  int
	body    string
	spans   map[string]map[string]any
	line    map[string]any
	events  map[string]map[string]any
	metrics map[string]float64
}

// observe sends a request and collects what it left behind, waiting until its log line, the last thing a request
// records, and its SERVER span are both done.
func (h *harness) observe(path, token, body string) observed {
	h.t.Helper()
	before := snapshot(h.t, h.metrics.Registry())
	resp := h.post(path, token, body)
	o := observed{status: resp.StatusCode, body: readBody(h.t, resp)}
	traceID := resp.Header.Get("X-Trace-Id")
	if traceID == "" {
		h.t.Fatal("no X-Trace-Id")
	}
	waitFor(h.t, "the request's log line and SERVER span", func() bool {
		o.line = h.requestLine(traceID)
		return o.line != nil && h.serverSpanEnded(traceID)
	})
	o.spans = map[string]map[string]any{}
	for _, s := range h.spans.Ended() {
		if s.SpanContext().TraceID().String() != traceID {
			continue
		}
		attrs := map[string]any{}
		for _, a := range s.Attributes() {
			attrs[string(a.Key)] = a.Value.AsInterface()
		}
		name := s.Name()
		for n := 2; o.spans[name] != nil; n++ {
			name = fmt.Sprintf("%s#%d", s.Name(), n) // retries make several attempt spans of one name
		}
		o.spans[name] = attrs
	}
	o.events = map[string]map[string]any{}
	h.events.mu.Lock()
	for _, rec := range h.events.recs {
		if rec.TraceID().String() != traceID {
			continue
		}
		attrs := map[string]any{}
		rec.WalkAttributes(func(kv attribute.KeyValue) bool {
			attrs[string(kv.Key)] = kv.Value.AsInterface()
			return true
		})
		o.events[rec.EventName()] = attrs
	}
	h.events.mu.Unlock()
	after := snapshot(h.t, h.metrics.Registry())
	o.metrics = map[string]float64{}
	for k, v := range after {
		if d := v - before[k]; d != 0 {
			o.metrics[k] = d
		}
	}
	return o
}

func (h *harness) requestLine(traceID string) map[string]any {
	for line := range strings.SplitSeq(h.logs.String(), "\n") {
		if !strings.Contains(line, traceID) || !strings.Contains(line, `"msg":"request"`) {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["trace_id"] == traceID {
			return m
		}
	}
	return nil
}

func (h *harness) serverSpanEnded(traceID string) bool {
	for _, s := range h.spans.Ended() {
		if s.SpanContext().TraceID().String() == traceID && strings.HasPrefix(s.Name(), "POST /") {
			return true
		}
	}
	return false
}

// snapshot reads every aigw, GenAI and HTTP series: a counter's or gauge's value, a histogram's count and sum.
func snapshot(t *testing.T, g prometheus.Gatherer) map[string]float64 {
	t.Helper()
	families, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range families {
		name := f.GetName()
		if !strings.HasPrefix(name, "aigw_") && !strings.HasPrefix(name, "gen_ai_") && !strings.HasPrefix(name, "http_") {
			continue
		}
		for _, m := range f.GetMetric() {
			var labels []string
			for _, l := range m.GetLabel() {
				labels = append(labels, l.GetName()+"="+l.GetValue())
			}
			sort.Strings(labels)
			key := name + "{" + strings.Join(labels, ",") + "}"
			switch {
			case m.Counter != nil:
				out[key] = m.Counter.GetValue()
			case m.Gauge != nil:
				out[key] = m.Gauge.GetValue()
			case m.Histogram != nil:
				out[key+"#count"] = float64(m.Histogram.GetSampleCount())
				out[key+"#sum"] = m.Histogram.GetSampleSum()
			}
		}
	}
	return out
}

// compareFields checks the rule for one set of fields: every field of the direct call is on the aliased call with an
// equal value, apart from those in skip, and the aliased call adds exactly the fields in added, with these values.
func compareFields(t *testing.T, what string, direct, aliased map[string]any, skip []string, added map[string]any) {
	t.Helper()
	for k, dv := range direct {
		if slices.Contains(skip, k) {
			continue
		}
		av, ok := aliased[k]
		if !ok {
			t.Errorf("%s: %s is on the direct call (%v) but missing on the aliased one", what, k, dv)
			continue
		}
		if !reflect.DeepEqual(dv, av) {
			t.Errorf("%s: %s differs: direct %v, aliased %v", what, k, dv, av)
		}
	}
	for k, av := range aliased {
		if _, ok := direct[k]; ok || slices.Contains(skip, k) {
			continue
		}
		want, ok := added[k]
		if !ok {
			t.Errorf("%s: the aliased call adds %s=%v, which isn't a documented alias field", what, k, av)
			continue
		}
		if !reflect.DeepEqual(want, av) {
			t.Errorf("%s: %s = %v, want %v", what, k, av, want)
		}
	}
	for k := range added {
		if _, ok := aliased[k]; !ok {
			t.Errorf("%s: the aliased call lacks %s", what, k)
		}
	}
}

// compareMetrics checks the rule for metrics: the aliased call changes the same series as the direct one by the same
// amounts, except that the request-scoped series carry aigw_alias. Timings and body sizes differ between any two
// calls, so only histogram counts are compared, and sums only for tokens. Connection reuse depends on the pool, not
// the request, and the aliased call writes one more TRACE line ("alias resolved"), so those series aren't compared.
func compareMetrics(t *testing.T, alias string, direct, aliased map[string]float64) {
	t.Helper()
	ignored := func(k string) bool {
		return strings.HasPrefix(k, "aigw_upstream_connect") || strings.HasPrefix(k, "aigw_log_messages_total") ||
			(strings.HasSuffix(k, "#sum") && !strings.Contains(k, "tokens"))
	}
	norm := map[string]float64{}
	for k, v := range aliased {
		if strings.Contains(k, "aigw_alias=") && !strings.Contains(k, "aigw_alias="+alias+",") && !strings.Contains(k, "aigw_alias="+alias+"}") {
			t.Errorf("aliased call changed %s without aigw_alias=%s", k, alias)
		}
		norm[strings.Replace(k, "aigw_alias="+alias, "aigw_alias=", 1)] = v
	}
	for k, dv := range direct {
		if ignored(k) {
			continue
		}
		if strings.Contains(k, "aigw_alias=") && !strings.Contains(k, "aigw_alias=,") && !strings.Contains(k, "aigw_alias=}") {
			t.Errorf("direct call changed %s with an alias", k)
		}
		if av, ok := norm[k]; !ok || av != dv {
			t.Errorf("metric %s: direct %v, aliased %v (present %v)", k, dv, av, ok)
		}
	}
	for k, av := range norm {
		if _, ok := direct[k]; !ok && !ignored(k) {
			t.Errorf("metric %s changed only on the aliased call (%v)", k, av)
		}
	}
}

// compareBodies checks that the responses match apart from the model, which names what each client asked for.
func compareBodies(t *testing.T, what string, direct, aliased observed, sentDirect, sentAlias string) {
	t.Helper()
	if direct.status != aliased.status {
		t.Errorf("%s: status %d direct, %d aliased", what, direct.status, aliased.status)
	}
	strip := func(s, sent string) string {
		s = strings.ReplaceAll(s, `"model":"`+sent+`"`, `"model":"SENT"`)
		return strings.ReplaceAll(s, `model \"`+sent+`\"`, `model \"SENT\"`) // the error text names the model as sent
	}
	if d, a := strip(direct.body, sentDirect), strip(aliased.body, sentAlias); d != a {
		t.Errorf("%s: bodies differ beyond the model:\ndirect  %s\naliased %s", what, d, a)
	}
}

func TestAliasObservabilityMatchesDirectCalls(t *testing.T) {
	alpha, beta, gamma := testutil.NewFake("m1", "e1"), testutil.NewFake("m1"), testutil.NewFake("m1")
	defer alpha.Close()
	defer beta.Close()
	defer gamma.Close()
	gamma.FailModels(http.StatusInternalServerError) // never ready
	h := newHarness(t, harnessOptions{logs: true, extra: `aliases:
  - { name: chat, target: alpha/m1 }
  - { name: embed, target: alpha/e1 }
  - { name: missing, target: alpha/gone }
  - { name: elsewhere, target: beta/m1 }
  - { name: cold, target: gamma/m1 }
telemetry: { logs: { details_events: always } }
`}, map[string]*testutil.Fake{"alpha": alpha, "beta": beta, "gamma": gamma})
	h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/m1", "")).Body.Close() // warm the pool

	const stream = `,"stream":true,"stream_options":{"include_usage":true}`
	cases := []struct {
		name, path, token, body, direct, alias string
		script                                 []testutil.Step
	}{
		{name: "chat", path: "/v1/chat/completions", token: tokenAgent, body: chatBody, direct: "alpha/m1", alias: "chat"},
		{name: "stream", path: "/v1/chat/completions", token: tokenAgent, body: `{"model":"%s","messages":[{"role":"user","content":"Hi"}]` + stream + `}`, direct: "alpha/m1", alias: "chat"},
		{name: "embeddings", path: "/v1/embeddings", token: tokenAgent, body: `{"model":"%s","input":"hi"}`, direct: "alpha/e1", alias: "embed"},
		{
			name: "retries exhausted", path: "/v1/chat/completions", token: tokenAgent, body: chatBody, direct: "alpha/m1", alias: "chat",
			script: []testutil.Step{{Status: 503}, {Status: 503}, {Status: 503}, {Status: 503}},
		},
		{name: "unknown_model", path: "/v1/chat/completions", token: tokenAgent, body: chatBody, direct: "alpha/gone", alias: "missing"},
		{name: "backend_unavailable", path: "/v1/chat/completions", token: tokenAgent, body: chatBody, direct: "gamma/m1", alias: "cold"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := func(model string) string {
				if strings.Count(c.body, "%s") == 2 {
					return fmt.Sprintf(c.body, model, "")
				}
				return fmt.Sprintf(c.body, model)
			}
			alpha.Script(c.script...)
			direct := h.observe(c.path, c.token, body(c.direct))
			alpha.Script(c.script...)
			aliased := h.observe(c.path, c.token, body(c.alias))
			if direct.line["model"] != c.direct {
				t.Errorf("the direct call's log line names %v", direct.line["model"])
			}

			compareBodies(t, "response", direct, aliased, c.direct, c.alias)
			if len(direct.spans) == 0 || !slices.Equal(slices.Sorted(maps.Keys(direct.spans)), slices.Sorted(maps.Keys(aliased.spans))) {
				t.Errorf("spans differ: direct %v, aliased %v", slices.Sorted(maps.Keys(direct.spans)), slices.Sorted(maps.Keys(aliased.spans)))
			}
			for name, d := range direct.spans {
				added := map[string]any{}
				if strings.HasPrefix(name, "POST /") || !strings.HasPrefix(name, "POST") {
					added["aigw.alias.name"] = c.alias // SERVER and GenAI spans; attempt spans are the backend's view
				}
				compareFields(t, "span "+name, d, aliased.spans[name], []string{"gen_ai.response.time_to_first_chunk"}, added)
			}
			compareFields(t, "log line", direct.line, aliased.line,
				[]string{"time", "duration", "trace_id", "span_id", "time_to_first_chunk"}, map[string]any{"alias": c.alias})
			if !slices.Equal(slices.Sorted(maps.Keys(direct.events)), slices.Sorted(maps.Keys(aliased.events))) {
				t.Errorf("events differ: direct %v, aliased %v", slices.Sorted(maps.Keys(direct.events)), slices.Sorted(maps.Keys(aliased.events)))
			}
			for name, d := range direct.events {
				compareFields(t, "event "+name, d, aliased.events[name], nil, map[string]any{"aigw.alias.name": c.alias})
			}
			compareMetrics(t, c.alias, direct.metrics, aliased.metrics)
		})
	}
}

func TestModelFieldsNameTheRealModel(t *testing.T) {
	alpha := testutil.NewFake("m1")
	defer alpha.Close()
	h := newHarness(t, harnessOptions{extra: `routing: { default_backend: alpha }
aliases: [{ name: chat, target: alpha/m1 }, { name: missing, target: alpha/gone }]
`}, map[string]*testutil.Fake{"alpha": alpha})
	for sent, want := range map[string]string{
		"alpha/m1":   "alpha/m1",
		"m1":         "alpha/m1", // the default backend's prefix is recorded too
		"chat":       "alpha/m1",
		"missing":    "alpha/gone", // refused, but the target is known
		"alpha/gone": "alpha/gone",
		"nosuch/m1":  "nosuch/m1", // doesn't resolve to a backend: as sent
	} {
		o := h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, sent, ""))
		if o.line["model"] != want || o.spans["POST /v1/chat/completions"]["aigw.model"] != want {
			t.Errorf("%s: log model %v, aigw.model %v, want %s", sent, o.line["model"], o.spans["POST /v1/chat/completions"]["aigw.model"], want)
		}
	}
	// Without a default backend, a name without a prefix doesn't resolve.
	plain := newHarness(t, harnessOptions{}, map[string]*testutil.Fake{"alpha": alpha})
	o := plain.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "m1", ""))
	if o.status != http.StatusBadRequest || o.line["model"] != "m1" || o.spans["POST /v1/chat/completions"]["aigw.model"] != "m1" {
		t.Errorf("bad_model: %d, log model %v, aigw.model %v", o.status, o.line["model"], o.spans["POST /v1/chat/completions"]["aigw.model"])
	}
}

func modelIDs(t *testing.T, h *harness, token string) []string {
	t.Helper()
	resp := h.do(http.MethodGet, "/v1/models", token, "", nil)
	var list struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(readBody(t, resp)), &list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range list.Data {
		ids = append(ids, m.ID+"@"+m.OwnedBy)
	}
	return ids
}

func TestAliasListingAndAvailability(t *testing.T) {
	alpha, beta := testutil.NewFake("m1", "m2"), testutil.NewFake("m1")
	defer alpha.Close()
	defer beta.Close()
	h := newHarness(t, harnessOptions{extra: `aliases:
  - { name: zed, target: alpha/m2 }
  - { name: chat, target: alpha/m1 }
  - { name: missing, target: alpha/gone }
  - { name: elsewhere, target: beta/m1 }
`}, map[string]*testutil.Fake{"alpha": alpha, "beta": beta})

	// Aliases first, in config order, each only while it would route; then every backend's models.
	want := []string{"zed@alpha", "chat@alpha", "elsewhere@beta", "alpha/m1@alpha", "alpha/m2@alpha", "beta/m1@beta"}
	if got := modelIDs(t, h, tokenAgent); !slices.Equal(got, want) {
		t.Errorf("list:\n got  %v\n want %v", got, want)
	}
	// A restricted client sees only the aliases of backends it may use.
	if got := modelIDs(t, h, tokenRestricted); !slices.Equal(got, []string{"zed@alpha", "chat@alpha", "alpha/m1@alpha", "alpha/m2@alpha"}) {
		t.Errorf("restricted list: %v", got)
	}
	for alias, want := range map[string]float64{"zed": 1, "chat": 1, "missing": 0, "elsewhere": 1} {
		if v := h.metric("aigw_alias_target_available", map[string]string{"aigw_alias": alias}); v != want {
			t.Errorf("aigw_alias_target_available{%s} = %v, want %v", alias, v, want)
		}
	}
	missingOn := func(backend string) any {
		var last any
		for _, s := range h.spansNamed("discover") {
			if attr(s, "aigw.backend") == backend {
				last = attr(s, "aigw.discovery.alias_targets_missing")
			}
		}
		return last
	}
	if got := missingOn("alpha"); got != int64(1) {
		t.Errorf("alpha's discover span: alias_targets_missing %v, want 1", got)
	}
	if !strings.Contains(h.logs.String(), `"msg":"alias target missing","component":"discovery","alias":"missing","target":"alpha/gone"`) {
		t.Error("a target missing from the first poll should be a WARN")
	}

	// Showing one model: an alias by its own name.
	resp := h.do(http.MethodGet, "/v1/models/chat", tokenAgent, "", nil)
	if m := decode(t, readBody(t, resp)); resp.StatusCode != 200 || m["id"] != "chat" || m["owned_by"] != "alpha" {
		t.Errorf("show chat: %d %v", resp.StatusCode, m)
	}
	// A missing target is a 404; an alias the client may not use is invisible to it, a name without a prefix: 400.
	for token, c := range map[string]struct {
		id   string
		want int
	}{tokenAgent: {"missing", 404}, tokenRestricted: {"elsewhere", 400}} {
		if resp := h.do(http.MethodGet, "/v1/models/"+c.id, token, "", nil); resp.StatusCode != c.want {
			t.Errorf("show %s: %d, want %d", c.id, resp.StatusCode, c.want)
		}
	}

	// The target vanishes: the alias leaves the list with it, and comes back with it.
	alpha.SetModels("m2")
	h.discover()
	if got := modelIDs(t, h, tokenAgent); slices.Contains(got, "chat@alpha") {
		t.Errorf("chat listed while its target is missing: %v", got)
	}
	if v := h.metric("aigw_alias_target_available", map[string]string{"aigw_alias": "chat"}); v != 0 {
		t.Errorf("chat available %v", v)
	}
	if got := missingOn("alpha"); got != int64(2) {
		t.Errorf("alias_targets_missing %v, want 2", got)
	}
	alpha.SetModels("m1", "m2")
	h.discover()
	if got := modelIDs(t, h, tokenAgent); !slices.Contains(got, "chat@alpha") {
		t.Errorf("chat not listed again: %v", got)
	}
	if !strings.Contains(h.logs.String(), `"msg":"alias target back","component":"discovery","alias":"chat"`) {
		t.Error("a returning target should be a NOTICE")
	}
}

func TestAliasForwardedTarget(t *testing.T) {
	alpha := testutil.NewFake()
	defer alpha.Close()
	h := newHarness(t, harnessOptions{
		noDiscovery: true, backendExtra: "    discovery: { enabled: false, models: [m1], unknown_models: forward }\n",
		extra: "aliases: [{ name: fwd, target: alpha/unlisted }]\n",
	}, map[string]*testutil.Fake{"alpha": alpha})
	if got := modelIDs(t, h, tokenAgent); !slices.Equal(got, []string{"fwd@alpha", "alpha/m1@alpha"}) {
		t.Errorf("list: %v", got)
	}
	resp := h.do(http.MethodGet, "/v1/models/fwd", tokenAgent, "", nil)
	if m := decode(t, readBody(t, resp)); resp.StatusCode != 200 || m["id"] != "fwd" || m["object"] != "model" {
		t.Errorf("show fwd: %d %v", resp.StatusCode, m)
	}
	if resp := h.do(http.MethodGet, "/v1/models/alpha/unlisted", tokenAgent, "", nil); resp.StatusCode != 404 {
		t.Errorf("a forwarded name a client made up isn't shown: %d", resp.StatusCode)
	}
	// A forwarded name a client made up is labelled "other"; an alias's target keeps its name (bounded by config).
	h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "alpha/unlisted", ""))
	h.observe("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "fwd", ""))
	if v := h.metric("gen_ai_client_inference_duration_seconds", map[string]string{"gen_ai_request_model": "other", "aigw_alias": ""}); v != 1 {
		t.Errorf("direct forwarded call labelled other: %v", v)
	}
	if v := h.metric("gen_ai_client_inference_duration_seconds", map[string]string{"gen_ai_request_model": "unlisted", "aigw_alias": "fwd"}); v != 1 {
		t.Errorf("aliased forwarded call keeps its model name: %v", v)
	}
	if alpha.Last().Body["model"] != "unlisted" {
		t.Errorf("the backend got %v", alpha.Last().Body["model"])
	}
}

func TestAliasInvisibleToClientsThatMayNotUseIt(t *testing.T) {
	alpha, beta := testutil.NewFake("m1"), testutil.NewFake("m1")
	defer alpha.Close()
	defer beta.Close()
	h := newHarness(t, harnessOptions{extra: "aliases: [{ name: elsewhere, target: beta/m1 }]\n"},
		map[string]*testutil.Fake{"alpha": alpha, "beta": beta})
	// The restricted client may use alpha only: for it, elsewhere is a name like any other it can't route.
	alias := h.observe("/v1/chat/completions", tokenRestricted, fmt.Sprintf(chatBody, "elsewhere", ""))
	none := h.observe("/v1/chat/completions", tokenRestricted, fmt.Sprintf(chatBody, "nosuchname", ""))
	compareBodies(t, "chat", none, alias, "nosuchname", "elsewhere")
	if alias.spans["POST /v1/chat/completions"]["aigw.alias.name"] != nil || alias.line["alias"] != nil {
		t.Errorf("the refused alias was resolved: %v %v", alias.spans["POST /v1/chat/completions"], alias.line)
	}
	if alias.line["outcome"] != none.line["outcome"] {
		t.Errorf("outcomes: alias %v, none %v", alias.line["outcome"], none.line["outcome"])
	}
	for _, id := range []string{"elsewhere", "nosuchname"} {
		resp := h.do(http.MethodGet, "/v1/models/"+id, tokenRestricted, "", nil)
		if body := readBody(t, resp); resp.StatusCode != 400 || !strings.Contains(body, "invalid_model") {
			t.Errorf("show %s: %d %s", id, resp.StatusCode, body)
		}
	}
	// A client that may use beta resolves it as usual.
	if resp := h.post("/v1/chat/completions", tokenAgent, fmt.Sprintf(chatBody, "elsewhere", "")); resp.StatusCode != 200 {
		t.Errorf("the alias for a client that may use it: %d", resp.StatusCode)
	}
}
