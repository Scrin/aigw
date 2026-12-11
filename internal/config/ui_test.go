package config

import (
	"strings"
	"testing"
	"time"
)

const uiHash = "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g"

func TestUIDefaults(t *testing.T) {
	cfg := mustParse(t, minimal)
	u := cfg.UI
	if u.Enabled || u.Path != "/ui" || u.Listen != "" || !u.RootRedirect || u.Auth.None || len(u.Auth.Users) != 0 {
		t.Errorf("UI defaults: %+v", u)
	}
	s := u.Auth.Session
	if s.IdleTimeout.D() != 8*time.Hour || s.MaxLifetime.D() != 7*24*time.Hour || s.MaxSessions != 1000 || s.SecureCookie != SecureCookieAuto {
		t.Errorf("session defaults: %+v", s)
	}
	if cfg.Telemetry.Traces.UI {
		t.Error("UI requests are traced by default")
	}
	if u.RecentRequests != 1000 || u.History.Window.D() != 15*time.Minute || u.History.Resolution.D() != time.Second {
		t.Errorf("live view defaults: %d %s %s", u.RecentRequests, u.History.Window, u.History.Resolution)
	}
	if st := u.Stream; st.Interval.D() != 100*time.Millisecond || st.Ping.D() != 15*time.Second || st.MaxStreams != 32 || st.Buffer != 64 {
		t.Errorf("stream defaults: %+v", st)
	}
}

func TestUIAuthBlockKeepsSessionDefaults(t *testing.T) {
	cfg := mustParse(t, minimal+`
ui:
  enabled: true
  auth:
    users: [{ name: alice, basic: { username: alice, password_hash: "`+uiHash+`" } }]
    session: { idle_timeout: 1h }
`)
	s := cfg.UI.Auth.Session
	if s.IdleTimeout.D() != time.Hour || s.MaxLifetime.D() != 7*24*time.Hour || s.MaxSessions != 1000 || s.SecureCookie != SecureCookieAuto {
		t.Errorf("a partial session block lost its defaults: %+v", s)
	}
	if got := cfg.UI.Auth.Users[0].EffectiveRole(); got != RoleViewer {
		t.Errorf("role %q, want viewer by default", got)
	}
}

func TestUIAuthNone(t *testing.T) {
	cfg := mustParse(t, minimal+"ui: { enabled: true, auth: none, allowed_hosts: [aigw.example.com, '*'] }\n")
	if !cfg.UI.Auth.None || cfg.UI.Auth.Session.MaxSessions != 1000 {
		t.Errorf("auth: none: %+v", cfg.UI.Auth)
	}
	if err := parseErr(t, minimal+"ui: { auth: open }\n"); !strings.Contains(err, "`none`") {
		t.Errorf("auth: open: %s", err)
	}
}

func TestUIValidation(t *testing.T) {
	alice := `{ name: alice, basic: { username: alice, password_hash: "` + uiHash + `" } }`
	for _, tc := range []struct{ yaml, want string }{
		{"ui: { enabled: true }", "ui.auth: set users"},
		{"ui: { path: ui }", "ui.path"},
		{"ui: { path: / }", "must not be / or end with one"},
		{"ui: { path: /ui/ }", "must not be / or end with one"},
		{"ui: { path: /v1/ui }", "under /v1"},
		{"ui: { path: /metrics }", "overlaps metrics.path"},
		{"ui: { path: /healthz }", "overlaps server.paths.healthz"},
		{"ui: { listen: nowhere }", "ui.listen"},
		{"ui: { listen: ':8080' }", "is server.listen or metrics.listen too"},
		{"ui: { allowed_hosts: [aigw.example.com] }", "applies only with `auth: none`"},
		{"ui: { auth: none, allowed_hosts: ['http://x'] }", "isn't a host name"},
		{"ui: { auth: { users: [{ name: alice }] } }", "has no credential"},
		{"ui: { auth: { users: [" + alice + ", " + alice + "] } }", "two UI users are named"},
		{"ui: { auth: { users: [{ name: a, bearer_token_hashes: [nope] }] } }", "isn't sha256"},
		{"ui: { auth: { users: [{ name: a, basic: { username: a, password_hash: x } }] } }", "isn't an argon2id hash"},
		// Shaped like a hash, but one auth couldn't check: the config reads hashes with auth's parser.
		{"ui: { auth: { users: [{ name: a, basic: { username: a, password_hash: '$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA' } }] } }", "argon2id needs m, t and p"},
		{"ui: { auth: { users: [{ name: a, basic: { username: a, password_hash: '$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2Fsd$aGFzaA' } }] } }", "salt isn't base64"},
		{"ui: { auth: { users: [{ name: a, basic: { username: a, password_hash: '$argon2id$v=19$m=1,m=2,t=1,p=1$AAAA$AAAA' } }] } }", "given twice"},
		{"ui: { auth: { users: [{ name: 'a b', bearer_token_hashes: [] }] } }", "must be letters"},
		{"ui: { auth: { users: [{ name: a, bearer_token_hashes: [\"sha256:" + strings.Repeat("ab", 32) + "\"], role: operator }] } }", "isn't one of viewer, admin"},
		{"ui: { auth: { session: { idle_timeout: 0s } } }", "ui.auth.session.idle_timeout"},
		{"ui: { auth: { session: { max_lifetime: 0s } } }", "ui.auth.session.max_lifetime"},
		{"ui: { auth: { session: { max_sessions: 0 } } }", "ui.auth.session.max_sessions"},
		{"ui: { auth: { session: { secure_cookie: sometimes } } }", "ui.auth.session.secure_cookie"},
		{"ui: { recent_requests: 0 }", "ui.recent_requests"},
		{"ui: { links: { trace: 'https://grafana.example.com/explore' } }", "has no {trace_id}"},
		{"ui: { links: { trace: 'https://grafana.example.com/t/{trace_id}?{span_id}' } }", "{span_id} isn't a placeholder"},
		{"ui: { links: { trace: 'grafana.example.com/{trace_id}' } }", "isn't an http or https URL"},
		{"ui: { links: { trace: 'https://u:p@grafana.example.com/{trace_id}' } }", "has credentials"},
		{"ui: { history: { resolution: 0s } }", "ui.history.resolution"},
		{"ui: { history: { window: 1s, resolution: 2s } }", "ui.history.window"},
		{"ui: { stream: { interval: 0s } }", "ui.stream.interval"},
		{"ui: { stream: { ping: 0s } }", "ui.stream.ping"},
		{"ui: { stream: { max_streams: 0 } }", "ui.stream.max_streams"},
		{"ui: { stream: { buffer: 0 } }", "ui.stream.buffer"},
	} {
		if err := parseErr(t, minimal+tc.yaml+"\n"); !strings.Contains(err, tc.want) {
			t.Errorf("%s: %s, want %q", tc.yaml, err, tc.want)
		}
	}
	// A Grafana Explore link, its JSON written out, with a time range.
	mustParse(t, minimal+`ui: { links: { trace: 'https://grafana.example.com/explore?left={"datasource":"tempo","queries":[{"query":"{trace_id}"}],"range":{"from":"{start_ms}","to":"{end_ms}"}}' } }`+"\n")
	// On its own listener, the UI's path may be anything but the root.
	mustParse(t, minimal+"ui: { listen: ':9100', path: /metrics }\n")
	// Off, the UI needs no users.
	mustParse(t, minimal+"ui: { enabled: false }\n")
}

func TestUIEffectiveMasksHashes(t *testing.T) {
	raw := minimal + `
ui:
  enabled: true
  auth:
    users: [{ name: alice, basic: { username: alice, password_hash: "` + uiHash + `" }, bearer_token_hashes: ["sha256:` + strings.Repeat("ab", 32) + `"] }]
`
	cfg := mustParse(t, raw)
	settings, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, s := range settings {
		got[s.Key] = s
		if strings.Contains(s.Value, strings.Repeat("ab", 32)) || strings.Contains(s.Value, "c2FsdHNhbHRzYWx0") {
			t.Errorf("%s shows a hash: %s", s.Key, s.Value)
		}
	}
	for key, want := range map[string]string{
		"ui.auth.users[alice].basic.username":      "alice",
		"ui.auth.users[alice].basic.password_hash": "$argon2id$…",
		"ui.auth.users[alice].effective.role":      "viewer",
		"ui.auth.session.max_sessions":             "1000",
		"ui.enabled":                               "true",
	} {
		if got[key].Value != want {
			t.Errorf("%s = %q, want %q", key, got[key].Value, want)
		}
	}
	if got["ui.enabled"].Source != FromConfig || got["ui.path"].Source != FromDefault {
		t.Errorf("sources: %+v %+v", got["ui.enabled"], got["ui.path"])
	}
	cfg = mustParse(t, minimal+"ui: { auth: none }\n")
	settings, _ = Effective(cfg, []byte(minimal+"ui: { auth: none }\n"))
	found := false
	for _, s := range settings {
		found = found || (s.Key == "ui.auth" && s.Value == "none" && s.Source == FromConfig)
	}
	if !found {
		t.Error("ui.auth: none isn't reported")
	}
}
