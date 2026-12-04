package metrics

import (
	"os"
	"strings"
	"testing"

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
	} {
		for _, v := range set {
			if !strings.Contains(doc, "`"+v+"`") {
				t.Errorf("docs/metrics.md doesn't describe the label value %s", v)
			}
		}
	}
}
