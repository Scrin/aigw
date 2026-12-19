package metrics

import (
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/testutil"
)

// TestClientsChanged: a client made at runtime gets its series at zero, as a configured one does at startup, and a
// deleted client's series go.
func TestClientsChanged(t *testing.T) {
	cfg := config.Default()
	cfg.Backends = []config.Backend{{Name: "b"}}
	m := New(cfg)
	m.Init(Bounds{
		Clients: map[string]config.Access{"file": {Backends: []string{"b"}}}, Backends: []string{"b"}, APIs: []string{"openai_chat_completions"},
		InferenceAPIs: []string{"openai_chat_completions"}, ModelAPIs: []string{"openai_chat_completions"},
	})
	reg := m.Registry()
	file, ci := config.Client{Name: "file"}, config.Client{Name: "ci", Backends: []string{"b"}}
	m.ClientsChanged(cfg.NewClientSet([]config.Client{file, ci}, map[string]string{"ci": config.SourceStore}, nil))
	if v := testutil.MetricValue(reg, "aigw_requests_total", map[string]string{"aigw_client": "ci", "outcome": "ok"}); v != 0 {
		t.Errorf("a new client's series: %v, want 0 (present)", v)
	}
	m.RequestFinished("ci", "b", "openai_chat_completions", "ok", "")
	m.ClientsChanged(cfg.NewClientSet([]config.Client{file}, nil, nil))
	if v := testutil.MetricValue(reg, "aigw_requests_total", map[string]string{"aigw_client": "ci"}); v >= 0 {
		t.Errorf("a deleted client's series are still there: %v", v)
	}
	if v := testutil.MetricValue(reg, "aigw_requests_total", map[string]string{"aigw_client": "file", "outcome": "ok"}); v != 0 {
		t.Errorf("the file client's series went too: %v", v)
	}
}
