package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/metrics"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlite"
	"github.com/Scrin/aigw/internal/store/storetest"
	"github.com/Scrin/aigw/internal/testutil"
)

// spendingConfig is a config whose client may spend 1 EUR a month, at a backend where every call costs 0.50. A month,
// as a day may end while a test runs.
func spendingConfig(fake *testutil.Fake, extra string) string {
	return `
server: { listen: "127.0.0.1:0" }
metrics: { auth: none }
clients:
  - { name: c, bearer_token_hashes: ["` + auth.HashToken("aigw_client") + `"], limits: { spending: { monthly: { EUR: 1 } } } }
backends:
  - name: fake
    apis: { openai: { base_url: "` + fake.BaseURL() + `" } }
    costs: { currency: EUR, prices: [{ model: m1, input: 0, output: 0, request: 0.5 }] }
` + extra
}

// spendingRun is aigw running, and its metrics.
type spendingRun struct {
	t    *testing.T
	base string
	m    *metrics.Metrics
	logs *syncBuffer
	stop func() error
}

func runSpending(t *testing.T, yaml string, h hooks) *spendingRun {
	t.Helper()
	r := &spendingRun{t: t}
	h.metrics = func(m *metrics.Metrics) { r.m = m }
	a, logs, stop := startServerWith(t, yaml, h)
	r.base, r.logs, r.stop = "http://"+a.API, logs, stop
	waitReady(t, r.base, "/readyz")
	return r
}

func (r *spendingRun) metric(name string, labels map[string]string) float64 {
	return testutil.MetricValue(r.m.Registry(), name, labels)
}

// used is the part of the client's monthly limit that's used.
func (r *spendingRun) used() float64 {
	return r.metric("aigw_client_spending_ratio", map[string]string{"aigw_client": "c", "window": "monthly"})
}

func (r *spendingRun) saves(op string) float64 {
	return r.metric("aigw_store_operations_total", map[string]string{"operation": op, "outcome": "ok"})
}

func (r *spendingRun) wait(what string, cond func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s\n%s", what, r.logs)
		}
	}
}

// spend uses the whole limit up: two calls go through, and the next is refused.
func (r *spendingRun) spend() {
	r.t.Helper()
	for i := range 2 {
		if c := chatCall(r.t, r.base); c != 200 {
			r.t.Fatalf("call %d: %d", i+1, c)
		}
	}
	r.wait("the limit to be used up", func() bool { return r.used() == 1 })
	if c := chatCall(r.t, r.base); c != 429 {
		r.t.Errorf("with the limit used up: %d", c)
	}
}

func (r *spendingRun) end() {
	r.t.Helper()
	if err := r.stop(); err != nil {
		r.t.Fatal(err)
	}
}

const inMemoryLine = `"msg":"spending limits are counted in memory: a restart resets them"`

// TestSpendingWithoutStore: a limit works from memory, and a restart starts the client from zero, as a line at startup
// says.
func TestSpendingWithoutStore(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	for range 2 {
		r := runSpending(t, spendingConfig(fake, ""), hooks{})
		if v := r.used(); v != 0 {
			t.Errorf("used at startup %v, want 0", v)
		}
		r.spend()
		r.end()
		if !strings.Contains(r.logs.String(), `"level":"INFO"`) || !strings.Contains(r.logs.String(), inMemoryLine) {
			t.Errorf("nothing says a restart resets the limits:\n%s", r.logs)
		}
	}
}

// TestSpendingAcrossRestarts: with a store, a limit used up stays so across a restart. store.spending.enabled: false
// counts in memory and deletes what was kept, so turning it on again starts from zero too.
func TestSpendingAcrossRestarts(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	path := filepath.Join(t.TempDir(), "aigw.db")
	conf := func(spending string) string {
		return spendingConfig(fake, "store: { driver: sqlite, sqlite: { path: "+path+" }, spending: { "+spending+" } }\n")
	}
	// An hour between saves: only the last one, at shutdown, can keep it.
	r := runSpending(t, conf("flush_interval: 1h"), hooks{})
	r.spend()
	if v := r.saves("spending_save"); v != 0 {
		t.Errorf("store.spending.flush_interval: 1h: saved %v times already", v)
	}
	r.end()
	if strings.Contains(r.logs.String(), inMemoryLine) {
		t.Error("a line says a restart resets the limits, though they're kept")
	}

	r = runSpending(t, conf("flush_interval: 10ms"), hooks{})
	if v := r.used(); v != 1 {
		t.Errorf("used after a restart %v, want 1", v)
	}
	if c := chatCall(t, r.base); c != 429 {
		t.Errorf("after a restart: %d", c)
	}
	r.end()

	r = runSpending(t, conf("enabled: false"), hooks{})
	if v := r.saves("spending_clear"); v != 1 {
		t.Errorf("store.spending.enabled: false: cleared %v times, want 1", v)
	}
	r.spend()
	r.end()
	if v := r.saves("spending_save"); v > 0 {
		t.Errorf("store.spending.enabled: false: saved %v times", v)
	}
	if !strings.Contains(r.logs.String(), inMemoryLine) {
		t.Error("nothing says a restart resets the limits")
	}

	r = runSpending(t, conf("flush_interval: 10ms"), hooks{})
	if v := r.used(); v != 0 {
		t.Errorf("used after the kept spending was deleted %v, want 0", v)
	}
	r.spend()
	r.wait("a save every 10 ms", func() bool { return r.saves("spending_save") >= 1 })
	r.end()
}

// TestSpendingSavedAgainAfterAnOutage: when the store comes back, it gets everything in memory again, as it may have
// lost some.
func TestSpendingSavedAgainAfterAnOutage(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	faulty := &storetest.Faulty{Driver: sqlite.Driver{}}
	r := runSpending(t, spendingConfig(fake, `
store:
  driver: sqlite
  sqlite: { path: `+filepath.Join(t.TempDir(), "aigw.db")+` }
  ping_interval: 20ms
  spending: { flush_interval: 10ms }
`), hooks{drivers: []store.Driver{faulty}})
	defer func() { _ = r.stop() }()
	r.spend()
	r.wait("the spending to be saved", func() bool { return r.saves("spending_save") >= 1 })
	time.Sleep(50 * time.Millisecond) // nothing more to save
	before := r.saves("spending_save")
	faulty.FailPings(errors.New("disk full"))
	r.wait("the store to go down", func() bool { c, _, _ := get(t, r.base+"/healthz", ""); return c == 503 })
	faulty.FailPings(nil)
	waitReady(t, r.base, "/readyz")
	r.wait("the spending to be saved again", func() bool { return r.saves("spending_save") > before })
	if c := chatCall(t, r.base); c != 429 {
		t.Errorf("after the outage: %d", c)
	}
}

// TestServeSpendingUnreadable: spending the store can't give back stops aigw at startup, as starting from zero would
// lift every limit.
func TestServeSpendingUnreadable(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	faulty := &storetest.Faulty{Driver: sqlite.Driver{}}
	faulty.FailSpendingLoads(errors.New("a record that can't be read"))
	file := filepath.Join(t.TempDir(), "aigw.yaml")
	yaml := spendingConfig(fake, "store: { driver: sqlite, sqlite: { path: "+filepath.Join(t.TempDir(), "aigw.db")+" } }\n")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &syncBuffer{}
	e := config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}
	err := runServer(ctx, file, e, logs, hooks{listening: func(server.Addrs) { cancel() }, drivers: []store.Driver{faulty}})
	if err == nil || !strings.Contains(err.Error(), "reading what clients spent") {
		t.Errorf("unreadable spending: %v", err)
	}
	if !strings.Contains(logs.String(), `"level":"CRITICAL","msg":"what clients spent can't be read"`) {
		t.Errorf("no CRITICAL line:\n%s", logs)
	}
}

// TestLimitsFromTheUI: a limit given to a client that has spent already counts what it spent; raising it lets the
// client carry on from the next request.
func TestLimitsFromTheUI(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	pw, _ := auth.HashPassword("pw")
	r := runSpending(t, spendingConfig(fake, `
ui:
  enabled: true
  auth:
    users: [{ name: ada, basic: { username: ada, password_hash: "`+pw+`" }, bearer_token_hashes: ["`+auth.HashToken("aigw_ui_ada")+`"], role: admin }]
store:
  driver: sqlite
  sqlite: { path: `+filepath.Join(t.TempDir(), "aigw.db")+` }
  clients: { enabled: true }
`), hooks{uiFiles: testUI})
	defer func() { _ = r.stop() }()
	edit := func(what, method, path, body string, want int) {
		t.Helper()
		if c, b := uiAs(t, r.base, "aigw_ui_ada", method, path, body); c != want {
			t.Fatalf("%s: %d %s", what, c, b)
		}
	}
	chat := func() int { return chatAs(t, r.base, "Bearer aigw_ci") }
	ratio := func() float64 {
		return r.metric("aigw_client_spending_ratio", map[string]string{"aigw_client": "ci", "window": "monthly"})
	}
	edit("a client without a limit", "POST", "/clients", `{"name":"ci","token":{"token":"aigw_ci"}}`, 201)
	for range 3 {
		if c := chat(); c != 200 {
			t.Fatalf("without a limit: %d", c)
		}
	}
	if v := ratio(); v != -1 {
		t.Errorf("a client without a limit has a ratio: %v", v)
	}
	edit("a limit under what it spent", "PATCH", "/clients/ci", `{"revision":1,"limits":{"spending":{"monthly":{"EUR":1}}}}`, 200)
	r.wait("what it spent to count", func() bool { return ratio() == 1.5 })
	if c := chat(); c != 429 {
		t.Errorf("with the new limit used up: %d", c)
	}
	edit("a raised limit", "PATCH", "/clients/ci", `{"revision":2,"limits":{"spending":{"monthly":{"EUR":3}}}}`, 200)
	if c := chat(); c != 200 {
		t.Errorf("with the limit raised: %d", c)
	}
	r.wait("the raised limit's use", func() bool { return near(ratio(), 2.0/3) })
	edit("no limit", "PATCH", "/clients/ci", `{"revision":3,"limits":null}`, 200)
	if v := ratio(); v != -1 {
		t.Errorf("a client whose limit was taken away has a ratio: %v", v)
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
