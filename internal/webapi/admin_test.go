package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clients"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
)

type actions struct {
	recorder
	mu2  sync.Mutex
	seen map[string]int
}

func (a *actions) UIAction(action, result string) {
	a.mu2.Lock()
	defer a.mu2.Unlock()
	a.seen[action+"/"+result]++
}
func (a *actions) StoreRefused(s string) { a.UIAction("store_refused", s) }

func (a *actions) count(k string) int { a.mu2.Lock(); defer a.mu2.Unlock(); return a.seen[k] }

type adminFixture struct {
	t     *testing.T
	srv   *httptest.Server
	dir   *clients.Directory
	down  atomic.Bool
	obs   *actions
	audit store.Clients
	reg   *backend.Registry
}

const adminConfig = `
clients: [{ name: laptop, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends: [{ name: b, apis: { openai: { base_url: "http://b.example.com/v1" } } }]
store: { driver: sqlite, sqlite: { path: /tmp/unused.db }, clients: { enabled: true } }
ui:
  enabled: true
  auth:
    users:
      - { name: vera, basic: { username: vera, password_hash: "$PW" }, bearer_token_hashes: ["%VERA"] }
      - { name: ada, basic: { username: ada, password_hash: "$PW" }, bearer_token_hashes: ["%ADA"], role: admin }
`

func newAdminFixture(t *testing.T) *adminFixture { return newAdminFixtureFrom(t, adminConfig) }

// newAdminFixtureFrom is newAdminFixture with a config of its own, its users as adminConfig's.
func newAdminFixtureFrom(t *testing.T, yaml string) *adminFixture {
	t.Helper()
	pw, _ := auth.HashPassword("pw")
	y := strings.NewReplacer("$PW", pw, "%VERA", auth.HashToken("aigw_ui_vera"), "%ADA", auth.HashToken("aigw_ui_ada")).Replace(yaml)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	f := &adminFixture{t: t, obs: &actions{recorder: recorder{events: map[string]int{}}, seen: map[string]int{}}}
	clk := clock.NewManual(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	st, _, _ := memory.Driver{Store: memory.New()}.Open(context.Background(), store.Options{Config: cfg})
	t.Cleanup(func() { _ = st.Close() })
	f.audit = st.Clients()
	uiAuth, _ := auth.ForUI(cfg, f.obs, clk)
	f.dir, err = clients.New(context.Background(), clients.Options{
		Config: cfg, Store: st.Clients(), Editable: true, Clock: clk, Observer: f.obs,
		HashPassword: func(_ context.Context, p string) (string, error) { return auth.HashPassword(p) },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.reg = backend.NewRegistry(cfg)
	hub := live.New(live.Options{Config: cfg, Registry: f.reg, Clock: clk, Store: st.Live()})
	s := cfg.UI.Auth.Session
	api := New(Options{
		Config: cfg, Auth: uiAuth, Observer: f.obs, Clock: clk, Hub: hub, Clients: f.dir, Router: router.New(f.reg, cfg),
		Files:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}),
		Sessions: NewSessions(clk, f.obs, s.IdleTimeout.D(), s.MaxLifetime.D(), s.MaxSessions),
		StoreErr: func() error {
			if f.down.Load() {
				return errors.New("down")
			}
			return nil
		},
	})
	mux := http.NewServeMux()
	for _, r := range api.Routes() {
		pattern := cfg.UIMount() + r.Path
		if r.Method != "" {
			pattern = r.Method + " " + pattern
		}
		mux.Handle(pattern, r.Handler)
	}
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// as sends a request as a UI user's token: a script, as admins' tools are.
func (f *adminFixture) as(user, method, path, body string) (int, string, http.Header) {
	f.t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+"/ui"+path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("Authorization", "Bearer aigw_ui_"+user)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestAdminManagesClients(t *testing.T) {
	f := newAdminFixture(t)
	code, body, _ := f.as("ada", "POST", "/api/clients", `{"name":"ci","description":"the CI","backends":["b"],"token":{"label":"ci","token":"aigw_ci"}}`)
	if code != 201 || strings.Contains(body, "aigw_ci") || strings.Contains(body, "sha256:") {
		t.Fatalf("create: %d %s", code, body)
	}
	var c clientJSON
	_ = json.Unmarshal([]byte(body), &c)
	if c.Source != "store" || c.Revision != 1 || len(c.Tokens) != 1 || c.Tokens[0].Label != "ci" {
		t.Errorf("created %+v", c)
	}
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":1,"enabled":false,"max_request_body":null}`)
	if code != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Errorf("update: %d %s", code, body)
	}
	if code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":1,"enabled":true}`); code != 409 || !strings.Contains(body, `"kind":"conflict"`) {
		t.Errorf("a stale update: %d %s", code, body)
	}
	if code, body, _ = f.as("ada", "PUT", "/api/clients/ci/basic", `{"username":"ci","password":"pw-ci"}`); code != 200 || strings.Contains(body, "argon2") || !strings.Contains(body, `"basic_username":"ci"`) {
		t.Errorf("basic: %d %s", code, body)
	}
	if code, _, _ = f.as("ada", "POST", "/api/clients/ci/tokens", `{"hash":"`+auth.HashToken("aigw_ci2")+`"}`); code != 200 {
		t.Errorf("add a token by its hash: %d", code)
	}
	code, body, _ = f.as("ada", "GET", "/api/clients/ci/export", "")
	if code != 200 || !strings.Contains(body, auth.HashToken("aigw_ci2")) || !strings.Contains(body, `"yaml":"- name: ci`) {
		t.Errorf("export: %d %s", code, body)
	}
	// A config-file client's hashes are never handed out.
	if code, body, _ = f.as("ada", "GET", "/api/clients/laptop/export", ""); code != 400 || strings.Contains(body, "sha256:") || !strings.Contains(body, "config file") {
		t.Errorf("a file client's export: %d %s", code, body)
	}
	if code, body, _ = f.as("ada", "POST", "/api/clients", `{"name":"p","basic":{"username":"p","password_hash":"$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA"}}`); code != 400 || !strings.Contains(body, "argon2id") {
		t.Errorf("a password hash auth can't read: %d %s", code, body)
	}
	if code, body, _ = f.as("ada", "POST", "/api/clients", `{"name":"x","backends":[]}`); code != 400 || !strings.Contains(body, "backends") {
		t.Errorf("an invalid client: %d %s", code, body)
	}
	// Viewers read, without credentials or reasons; they write nothing.
	code, body, _ = f.as("vera", "GET", "/api/clients", "")
	if code != 200 || strings.Contains(body, `"tokens"`) || strings.Contains(body, "basic_username") || !strings.Contains(body, `"name":"ci"`) {
		t.Errorf("a viewer's list: %d %s", code, body)
	}
	if code, _, _ = f.as("vera", "DELETE", "/api/clients/ci?revision=4", "{}"); code != 403 {
		t.Errorf("a viewer's delete: %d", code)
	}
	if code, _, _ = f.as("vera", "GET", "/api/audit", ""); code != 403 {
		t.Errorf("a viewer reads the audit: %d", code)
	}
	// The audit has every admin's change, refusals included, and no credential; a viewer's refusal is logged and
	// counted, not stored, so viewers can't grow it.
	code, body, _ = f.as("ada", "GET", "/api/audit", "")
	if code != 200 || strings.Contains(body, `"result":"forbidden"`) || !strings.Contains(body, `"result":"invalid"`) || !strings.Contains(body, `"action":"basic_set"`) ||
		strings.Contains(body, "pw-ci") || strings.Contains(body, "aigw_ci") {
		t.Errorf("audit: %d %s", code, body)
	}
	if code, _, _ = f.as("ada", "DELETE", "/api/clients/ci?revision=4", "{}"); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if f.obs.count("client_create/ok") != 1 || f.obs.count("client_delete/forbidden") != 1 || f.obs.count("client_update/conflict") != 1 {
		t.Errorf("actions %v", f.obs.seen)
	}
}

func TestGenerateIsNeverCached(t *testing.T) {
	f := newAdminFixture(t)
	code, body, h := f.as("ada", "POST", "/api/credentials/generate", `{"kind":"token"}`)
	if code != 200 || !strings.Contains(body, `"value":"aigw_`) || h.Get("Cache-Control") != "no-store" {
		t.Errorf("generate: %d %s %v", code, body, h)
	}
	if code, _, _ = f.as("vera", "POST", "/api/credentials/generate", `{"kind":"token"}`); code != 403 {
		t.Errorf("a viewer generates: %d", code)
	}
}

func TestActionsWaitForTheStore(t *testing.T) {
	f := newAdminFixture(t)
	f.down.Store(true)
	code, _, h := f.as("ada", "POST", "/api/clients", `{"name":"ci","token":{"token":"aigw_ci"}}`)
	if code != 503 || h.Get("Retry-After") == "" {
		t.Errorf("a change while the store is down: %d", code)
	}
	if f.obs.count("store_refused/ui_action") != 1 {
		t.Errorf("not counted: %v", f.obs.seen)
	}
	if code, _, _ := f.as("ada", "GET", "/api/clients", ""); code != 200 {
		t.Errorf("reading the clients while the store is down: %d", code)
	}
}

func TestResetIsAnAdmins(t *testing.T) {
	f := newAdminFixture(t)
	if code, _, _ := f.as("vera", "POST", "/api/live/reset", "{}"); code != 403 {
		t.Errorf("a viewer resets: %d", code)
	}
	if code, _, _ := f.as("ada", "POST", "/api/live/reset", "{}"); code != 204 {
		t.Errorf("an admin resets: %d", code)
	}
	entries, _ := f.audit.Audit(context.Background(), store.AuditQuery{Limit: 5})
	if len(entries) == 0 || entries[0].Action != "live_reset" || entries[0].Result != "ok" {
		t.Errorf("audit %+v", entries)
	}
}

func TestNoAuthNeverAdmin(t *testing.T) {
	cfg, err := config.Parse([]byte(testUIConfig + "ui: { enabled: true, auth: none }\n"))
	if err != nil {
		t.Fatal(err)
	}
	api := New(Options{Config: cfg, Files: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), Observer: observe.Nop{}})
	mux := http.NewServeMux()
	for _, r := range api.Routes() {
		p := cfg.UIMount() + r.Path
		if r.Method != "" {
			p = r.Method + " " + p
		}
		mux.Handle(p, r.Handler)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/ui/api/clients", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("without auth, a change: %d", resp.StatusCode)
	}
}
