package config

import (
	"strings"
	"testing"
	"time"
)

func TestStoreDefaults(t *testing.T) {
	cfg := mustParse(t, minimal)
	st := cfg.Store
	if st.Driver != "" || st.SQLite.Path != "" {
		t.Errorf("a store by default: %+v", st)
	}
	if st.Timeout.D() != 10*time.Second || st.PingInterval.D() != 5*time.Second || st.PingTimeout.D() != 5*time.Second ||
		st.SQLite.BusyTimeout.D() != 5*time.Second {
		t.Errorf("store defaults: %+v", st)
	}
	if cfg.Telemetry.Traces.Store {
		t.Error("the store's background work is traced by default")
	}
	l := st.Live
	if l.Enabled || l.Instance != "default" || l.FlushInterval.D() != 5*time.Second || l.MaxAge.D() != 7*24*time.Hour || !l.ClientDetails {
		t.Errorf("store.live defaults: %+v", l)
	}
	if st.Sessions.Enabled {
		t.Error("sessions are kept by default")
	}
	c := st.Clients
	if c.Enabled || c.MaxClients != 1000 || c.MaxTokens != 10 || c.MaxDescription != 500 || c.MaxModelPatterns != 100 || c.AuditMaxAge.D() != 365*24*time.Hour {
		t.Errorf("store.clients defaults: %+v", c)
	}
}

func TestNoFileClientsWithStoreClients(t *testing.T) {
	base := `
metrics: { auth: none }
backends: [{ name: b, apis: { openai: { base_url: "http://b.example.com/v1" } } }]
`
	if _, err := Parse([]byte(base)); err == nil || !strings.Contains(err.Error(), "at least one client is needed") {
		t.Errorf("no clients without store.clients: %v", err)
	}
	if _, err := Parse([]byte(base + "store: { driver: sqlite, sqlite: { path: /tmp/a.db }, clients: { enabled: true } }\n")); err != nil {
		t.Errorf("no file clients with store.clients: %v", err)
	}
}

func TestCheckStoreClient(t *testing.T) {
	cfg := mustParse(t, minimal)
	big := ByteSize(64 << 20)
	for _, tc := range []struct {
		c    Client
		want string
	}{
		{Client{Name: "ok", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}}, ""},
		{Client{Name: "bad name", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}}, "name:"},
		{Client{Name: "none"}, "credentials: a client needs a token"},
		{Client{Name: "b", BearerTokenHashes: []string{"sha256:x"}}, "bearer_token_hashes[0]: isn't sha256"},
		{Client{Name: "b", Basic: &Basic{Username: "u:1", PasswordHash: "x"}}, "basic.username: must be set and can't contain ':'"},
		{Client{Name: "b", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}, Backends: []string{"nowhere"}}, `backends[0]: no backend is named "nowhere"`},
		{Client{Name: "b", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}, Backends: []string{}}, "backends: an empty list would allow nothing"},
		{Client{Name: "b", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}, MaxRequestBody: &big}, "max_request_body: is more than server.max_request_body"},
		{Client{Name: "b", BearerTokenHashes: []string{"sha256:" + strings.Repeat("ab", 32)}, CaptureContent: "SPAN_ONLY"}, "capture_content: can only be set in the config file"},
	} {
		err := cfg.CheckStoreClient(&tc.c)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%+v: %v", tc.c, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%+v: %v, want %q", tc.c, err, tc.want)
		}
	}
}

func TestStoreSQLite(t *testing.T) {
	cfg := mustParse(t, minimal+"store: { driver: sqlite, ping_interval: 2s, sqlite: { path: /var/lib/aigw/aigw.db } }\n")
	if cfg.Store.Driver != DriverSQLite || cfg.Store.SQLite.Path != "/var/lib/aigw/aigw.db" || cfg.Store.PingInterval.D() != 2*time.Second {
		t.Errorf("store: %+v", cfg.Store)
	}
	if cfg.Store.PingTimeout.D() != 5*time.Second {
		t.Error("a partial store block lost its defaults")
	}
}

func TestStoreValidation(t *testing.T) {
	for _, tc := range []struct{ yaml, want string }{
		{"store: { driver: postgres }", `store.driver: unknown driver "postgres"`},
		{"store: { driver: sqlite }", "store.sqlite.path: must be set with store.driver: sqlite"},
		{"store: { sqlite: { path: /tmp/a.db } }", "store.sqlite.path: is set, but store.driver isn't sqlite"},
		{"store: { driver: sqlite, sqlite: { path: '/tmp/a?.db' } }", "store.sqlite.path: can't contain '?'"},
		{"store: { timeout: 0s }", "store.timeout: must be more than 0"},
		{"store: { ping_interval: 0s }", "store.ping_interval: must be more than 0"},
		{"store: { ping_timeout: -1s }", "store.ping_timeout: must be more than 0"},
		{"store: { sqlite: { busy_timeout: 0s } }", "store.sqlite.busy_timeout: must be more than 0"},
		{"store: { live: { enabled: true } }", "store.live.enabled: needs a store: set store.driver"},
		{"store: { driver: sqlite, sqlite: { path: /tmp/a.db }, live: { enabled: true } }", "store.live.enabled: keeps the web UI's live view: set ui.enabled"},
		{"store: { live: { instance: 'a b' } }", "store.live.instance: \"a b\" must be letters"},
		{"store: { live: { flush_interval: 0s } }", "store.live.flush_interval: must be more than 0"},
		{"store: { live: { max_age: 0s } }", "store.live.max_age: must be more than 0"},
		{"store: { sessions: { enabled: true } }", "store.sessions.enabled: needs a store: set store.driver"},
		{"store: { clients: { enabled: true } }", "store.clients.enabled: needs a store: set store.driver"},
		{"store: { clients: { max_tokens: 0 } }", "store.clients: max_clients, max_tokens, max_description and max_model_patterns must be more than 0"},
		{"store: { clients: { max_model_patterns: 0 } }", "max_model_patterns must be more than 0"},
		{"store: { clients: { audit_max_age: 0s } }", "store.clients.audit_max_age: must be more than 0"},
		{"store: { driver: sqlite, sqlite: { path: /tmp/a.db }, sessions: { enabled: true } }", "store.sessions.enabled: keeps the web UI's sessions: set ui.enabled"},
		{"store: { driver: sqlite, sqlite: { path: /tmp/a.db }, sessions: { enabled: true } }\nui: { enabled: true, auth: none }", "with ui.auth: none there are none"},
	} {
		_, err := Parse([]byte(minimal + tc.yaml + "\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.yaml, err, tc.want)
		}
	}
}
