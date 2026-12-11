package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/testutil"
)

// chatCall makes one chat call as the client c.
func chatCall(t *testing.T, base string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","messages":[]}`))
	req.Header.Set("Authorization", "Bearer aigw_client")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestLiveViewKeptAcrossRestart: with store.live and store.sessions, a restart brings back the recent requests, the
// totals and the logins; the totals after it are those before plus what came since, while Prometheus's counters start
// again, as counters do. Turning store.sessions off ends the sessions kept.
func TestLiveViewKeptAcrossRestart(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	dir := t.TempDir()
	cfg := func(sessions bool) string {
		s := "false"
		if sessions {
			s = "true"
		}
		return settingsConfig(fake, `
ui: { enabled: true, auth: { users: [`+uiUser(t)+`] } }
store:
  driver: sqlite
  sqlite: { path: `+filepath.Join(dir, "aigw.db")+` }
  live: { enabled: true, flush_interval: 50ms }
  sessions: { enabled: `+s+` }
`, "")
	}
	conf := cfg(true)
	var hub *live.Hub
	var m *metrics.Metrics
	h := hooks{uiFiles: testUI, hub: func(x *live.Hub) { hub = x }, metrics: func(x *metrics.Metrics) { m = x }}
	a, _, stop := startServerWith(t, conf, h)
	base := "http://" + a.API
	waitReady(t, base, "/readyz")
	for range 2 {
		if c := chatCall(t, base); c != 200 {
			t.Fatalf("chat: %d", c)
		}
	}
	cookies := uiLogin(t, base+"/ui", nil)
	if len(cookies) == 0 {
		t.Fatal("no session cookie")
	}
	deadline := time.Now().Add(5 * time.Second)
	for testutil.MetricValue(m.Registry(), "aigw_ui_persist_last_save_timestamp_seconds", nil) <= 0 {
		if time.Now().After(deadline) {
			t.Fatal("no save")
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := hub.Totals()
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	a, logs, stop := startServerWith(t, conf, h)
	base = "http://" + a.API
	waitReady(t, base, "/readyz")
	if after := hub.Totals(); after.Requests != before.Requests || after.Tokens != before.Tokens {
		t.Errorf("totals before the restart %+v, after %+v", before, after)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_ui_restored_total", map[string]string{"kind": "requests", "result": "restored"}); v != 2 {
		t.Errorf("requests restored %v, want 2\n%s", v, logs)
	}
	req, _ := http.NewRequest("GET", base+"/ui/api/session", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("the login from before the restart: %d", resp.StatusCode)
	}
	if c := chatCall(t, base); c != 200 {
		t.Fatalf("chat: %d", c)
	}
	if got := hub.Totals().Requests; got != before.Requests+1 {
		t.Errorf("totals after one more call %d, want %d", got, before.Requests+1)
	}
	if v := testutil.MetricValue(m.Registry(), "aigw_requests_total", map[string]string{"outcome": "ok"}); v != 1 {
		t.Errorf("Prometheus counts %v calls since the restart, want 1: counters start again", v)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// store.sessions off: the kept sessions are cleared at startup, and the login is gone.
	a, _, stop = startServerWith(t, cfg(false), h)
	defer func() { _ = stop() }()
	base = "http://" + a.API
	if v := testutil.MetricValue(m.Registry(), "aigw_store_operations_total", map[string]string{"operation": "sessions_clear", "outcome": "ok"}); v != 1 {
		t.Errorf("sessions cleared %v times, want 1", v)
	}
	req, _ = http.NewRequest("GET", base+"/ui/api/session", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("a login kept while store.sessions was on, after turning it off: %d", resp.StatusCode)
	}
}
