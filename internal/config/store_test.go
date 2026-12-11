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
		{"store: { driver: sqlite, sqlite: { path: /tmp/a.db }, sessions: { enabled: true } }", "store.sessions.enabled: keeps the web UI's sessions: set ui.enabled"},
		{"store: { driver: sqlite, sqlite: { path: /tmp/a.db }, sessions: { enabled: true } }\nui: { enabled: true, auth: none }", "with ui.auth: none there are none"},
	} {
		_, err := Parse([]byte(minimal + tc.yaml + "\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.yaml, err, tc.want)
		}
	}
}
