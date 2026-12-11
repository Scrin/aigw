package metrics

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

// TestMetricsDocumented fails when docs/metrics.md misses a metric, one of its labels in its row, or a value of the
// fixed label sets, so the reference can't fall behind the code.
func TestMetricsDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/metrics.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	rows := map[string]string{}
	for line := range strings.SplitSeq(doc, "\n") {
		if strings.HasPrefix(line, "| `") {
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "| `"), "`")
			rows[name] = line
		}
	}
	for _, d := range New(config.Default()).Defs() {
		row, ok := rows[d.Name]
		if !ok {
			t.Errorf("docs/metrics.md has no row for %s", d.Name)
			continue
		}
		if !strings.Contains(row, "| "+d.Type+" |") {
			t.Errorf("docs/metrics.md: %s isn't a %s", d.Name, d.Type)
		}
		for _, l := range d.Labels {
			if !strings.Contains(row, "`"+l+"`") {
				t.Errorf("docs/metrics.md: %s's row doesn't list the label %s", d.Name, l)
			}
		}
	}
	for _, set := range [][]string{
		observe.RequestOutcomes, observe.RejectionReasons, observe.AttemptOutcomes, observe.RetryReasons,
		observe.PollOutcomes, observe.Signals, observe.ContentSignals, observe.GenAIEvents, observe.RelaxedSettings,
		observe.UISessionEndReasons, observe.UIRefusals, observe.UIStreamRefusals, observe.UIStreamEndReasons, observe.UIEvents,
		observe.StoreOperations, observe.StoreOutcomes, observe.StoreSurfaces, observe.UIRestoreKinds, observe.UIRestoreResults,
		observe.ClientSources, observe.HeldBackReasons, observe.UIActions, observe.UIActionResults, observe.AuthCacheEvictionReasons,
	} {
		for _, v := range set {
			if !strings.Contains(doc, "`"+v+"`") {
				t.Errorf("docs/metrics.md doesn't describe the label value %s", v)
			}
		}
	}
}

// TestShippedRulesAndDashboardUseDocumentedMetrics fails when the shipped alert rules or Grafana dashboard use a metric
// docs/metrics.md doesn't describe, and checks that each alert names a severity and a summary.
func TestShippedRulesAndDashboardUseDocumentedMetrics(t *testing.T) {
	known, labels := map[string]bool{}, map[string]bool{}
	for _, d := range New(config.Default()).Defs() {
		known[d.Name] = true
		for _, l := range d.Labels {
			labels[l] = true
		}
	}
	metricRE := regexp.MustCompile(`\b(aigw_[a-z_]+|gen_ai_[a-z_]+|http_(?:server|client)_[a-z_]+)\b`)
	check := func(file, text string) {
		for _, m := range metricRE.FindAllString(text, -1) {
			base := m
			for _, suffix := range []string{"_bucket", "_sum", "_count"} {
				base = strings.TrimSuffix(base, suffix)
			}
			if !known[base] && !labels[m] {
				t.Errorf("%s uses %s, which docs/metrics.md doesn't describe", file, m)
			}
		}
	}
	rules, err := os.ReadFile("../../deploy/prometheus/aigw-rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Groups []struct {
			Rules []struct {
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(rules, &parsed); err != nil {
		t.Fatalf("the alert rules aren't YAML: %v", err)
	}
	n := 0
	for _, g := range parsed.Groups {
		for _, r := range g.Rules {
			n++
			check("aigw-rules.yaml", r.Expr)
			if r.Alert == "" || r.Labels["severity"] == "" || r.Annotations["summary"] == "" {
				t.Errorf("rule %q lacks an alert name, severity or summary", r.Alert)
			}
		}
	}
	if n == 0 {
		t.Error("no alert rules")
	}
	dash, err := os.ReadFile("../../deploy/grafana/aigw.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(dash) {
		t.Fatal("the dashboard isn't JSON")
	}
	check("aigw.json", string(dash))
}
