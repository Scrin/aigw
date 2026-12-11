package webapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/observe"
)

// recorder records what the UI reports.
type recorder struct {
	observe.Nop
	mu            sync.Mutex
	sessions      int
	ended         []string
	refused       []string
	attempts      []string
	streams       int
	streamRefused []string
	streamEnds    []string
	events        map[string]int
}

func (r *recorder) UIStreams(d int) { r.mu.Lock(); r.streams += d; r.mu.Unlock() }
func (r *recorder) UIStreamRefused(s string) {
	r.mu.Lock()
	r.streamRefused = append(r.streamRefused, s)
	r.mu.Unlock()
}

func (r *recorder) UIStreamEnded(s string) {
	r.mu.Lock()
	r.streamEnds = append(r.streamEnds, s)
	r.mu.Unlock()
}
func (r *recorder) UIStreamEvent(e string, _ int) { r.mu.Lock(); r.events[e]++; r.mu.Unlock() }

func (r *recorder) UISessions(n int)        { r.mu.Lock(); r.sessions = n; r.mu.Unlock() }
func (r *recorder) UISessionEnded(s string) { r.mu.Lock(); r.ended = append(r.ended, s); r.mu.Unlock() }

func (r *recorder) UIRefused(s string) { r.mu.Lock(); r.refused = append(r.refused, s); r.mu.Unlock() }

func (r *recorder) AuthAttempt(realm, scheme, result string) {
	r.mu.Lock()
	r.attempts = append(r.attempts, realm+"/"+scheme+"/"+result)
	r.mu.Unlock()
}

func (r *recorder) snapshot() (int, []string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions, slices.Clone(r.ended), slices.Clone(r.refused)
}

type fixture struct {
	t    *testing.T
	clk  *clock.Manual
	obs  *recorder
	hub  *live.Hub
	api  *API
	srv  *httptest.Server
	host string
}

const testUIConfig = `
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends: [{ name: b, apis: { openai: { base_url: "http://b.example.com/v1" } } }]
`

func newFixture(t *testing.T, ui string) *fixture {
	t.Helper()
	pw, err := auth.HashPassword("pw-alice")
	if err != nil {
		t.Fatal(err)
	}
	ui = strings.ReplaceAll(ui, "$PW", pw)
	cfg, err := config.Parse([]byte(testUIConfig + ui))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, clk: clock.NewManual(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)), obs: &recorder{events: map[string]int{}}}
	a, err := auth.ForUI(cfg, f.obs, f.clk)
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.UI.Auth.Session
	files := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>the UI</html>") })
	f.hub = live.New(live.Options{Config: cfg, Registry: backend.NewRegistry(cfg), Clock: f.clk})
	f.api = New(Options{
		Config: cfg, Auth: a, Observer: f.obs, Clock: f.clk, Files: files, Hub: f.hub,
		Sessions: NewSessions(f.clk, f.obs, s.IdleTimeout.D(), s.MaxLifetime.D(), s.MaxSessions),
	})
	mux := http.NewServeMux()
	for _, r := range f.api.Routes() {
		pattern := cfg.UIMount() + r.Path
		if r.Method != "" {
			pattern = r.Method + " " + pattern
		}
		mux.Handle(pattern, r.Handler)
	}
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	f.host = strings.TrimPrefix(f.srv.URL, "http://")
	return f
}

const alice = "ui: { enabled: true, %EXTRA auth: { users: [{ name: alice, basic: { username: alice, password_hash: \"$PW\" }, bearer_token_hashes: [\"%TOKEN\"] }] } }\n"

func aliceConfig() string { return aliceWith("") }

// aliceWith is alice's config with more ui settings, written as "key: value, ".
func aliceWith(extra string) string {
	return strings.NewReplacer("%TOKEN", auth.HashToken("aigw_ui_alice"), "%EXTRA", extra).Replace(alice)
}

// do sends a request; headers may set Host. It returns the status, the cookies set and the body.
func (f *fixture) do(method, path, body string, headers map[string]string, cookies ...*http.Cookie) (int, []*http.Cookie, string) {
	f.t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+path, strings.NewReader(body))
	for k, v := range headers {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Cookies(), string(b)
}

var jsonHeaders = map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}

// login logs alice in.
func (f *fixture) login() (int, *http.Cookie) {
	f.t.Helper()
	code, cookies, _ := f.do("POST", "/ui/api/login", `{"username":"alice","password":"pw-alice"}`, jsonHeaders)
	if len(cookies) == 0 {
		return code, nil
	}
	return code, cookies[0]
}

func TestLoginSessionLogout(t *testing.T) {
	f := newFixture(t, aliceConfig())
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil); code != 401 {
		t.Errorf("session without a login: %d, want 401", code)
	}
	code, c := f.login()
	if code != 200 || c == nil {
		t.Fatalf("login: %d %v", code, c)
	}
	if c.Name != cookieName || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/ui/" || c.MaxAge != 0 || len(c.Value) < 40 {
		t.Errorf("cookie: %+v", c)
	}
	code, _, body := f.do("GET", "/ui/api/session", "", nil, c)
	if code != 200 || !strings.Contains(body, `"user":"alice"`) || !strings.Contains(body, `"role":"viewer"`) || !strings.Contains(body, `"via":"session"`) {
		t.Errorf("session: %d %s", code, body)
	}
	if n, _, _ := f.obs.snapshot(); n != 1 {
		t.Errorf("sessions gauge %d, want 1", n)
	}
	code, cookies, _ := f.do("POST", "/ui/api/logout", "{}", jsonHeaders, c)
	if code != 204 || len(cookies) != 2 || cookies[0].MaxAge >= 0 {
		t.Errorf("logout: %d %v", code, cookies)
	}
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 401 {
		t.Errorf("session after logout: %d, want 401", code)
	}
	n, ended, refused := f.obs.snapshot()
	if n != 0 || !slices.Equal(ended, []string{"logout"}) || !slices.Equal(refused, []string{"unauthenticated", "unauthenticated"}) {
		t.Errorf("after logout: sessions %d, ended %v, refused %v", n, ended, refused)
	}
}

func TestLoginFailuresLookAlike(t *testing.T) {
	f := newFixture(t, aliceConfig())
	_, _, wrong := f.do("POST", "/ui/api/login", `{"username":"alice","password":"nope"}`, jsonHeaders)
	_, _, unknown := f.do("POST", "/ui/api/login", `{"username":"mallory","password":"nope"}`, jsonHeaders)
	if wrong != unknown || !strings.Contains(wrong, "wrong username or password") {
		t.Errorf("a wrong password and an unknown user answer differently: %q, %q", wrong, unknown)
	}
	if code, _, _ := f.do("POST", "/ui/api/login", `{"user":"alice"}`, jsonHeaders); code != 400 {
		t.Errorf("a body that isn't a login: %d, want 400", code)
	}
	f.obs.mu.Lock()
	defer f.obs.mu.Unlock()
	if !slices.Contains(f.obs.attempts, "ui/basic/wrong_secret") || !slices.Contains(f.obs.attempts, "ui/basic/unknown") {
		t.Errorf("auth attempts %v", f.obs.attempts)
	}
}

func TestWritesMustBeSameOriginJSON(t *testing.T) {
	f := newFixture(t, aliceConfig())
	body := `{"username":"alice","password":"pw-alice"}`
	for _, tc := range []struct {
		what    string
		headers map[string]string
		code    int
		reason  string
	}{
		{"another site", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}, 403, "cross_site"},
		{"a sibling site", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "same-site"}, 403, "cross_site"},
		{"another origin", map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example.com"}, 403, "cross_site"},
		{"a form", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "same-origin"}, 415, "not_json"},
		{"text", map[string]string{"Content-Type": "text/plain"}, 415, "not_json"},
		{"its own origin", map[string]string{"Content-Type": "application/json", "Origin": "http://" + f.host}, 200, ""},
		{"a program", map[string]string{"Content-Type": "application/json"}, 200, ""},
	} {
		_, _, before := f.obs.snapshot()
		code, _, msg := f.do("POST", "/ui/api/login", body, tc.headers)
		_, _, after := f.obs.snapshot()
		if code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.what, code, msg, tc.code)
		}
		if tc.reason != "" && (len(after) != len(before)+1 || after[len(after)-1] != tc.reason) {
			t.Errorf("%s: refusals %v, want %s counted", tc.what, after, tc.reason)
		}
	}
}

func TestHeaderCredentials(t *testing.T) {
	f := newFixture(t, aliceConfig())
	for _, tc := range []struct {
		what, authz string
		code        int
	}{
		{"a UI user's token", "Bearer aigw_ui_alice", 200},
		{"a UI user's password", basicAuth("alice", "pw-alice"), 200},
		{"a wrong token", "Bearer aigw_nope", 401},
		{"a wrong password", basicAuth("alice", "nope"), 401},
	} {
		req, _ := http.NewRequest("GET", f.srv.URL+"/ui/api/session", nil)
		req.Header.Set("Authorization", tc.authz)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.what, resp.StatusCode, b, tc.code)
		}
		if tc.code == 200 && !strings.Contains(string(b), `"via":"header"`) {
			t.Errorf("%s: %s", tc.what, b)
		}
		// A Basic challenge would make a browser prompt and then attach the password to every request by itself.
		if ch := resp.Header.Get("WWW-Authenticate"); tc.code == 401 && (!strings.HasPrefix(ch, "Bearer ") || strings.Contains(ch, "Basic")) {
			t.Errorf("%s: challenge %q, want Bearer only", tc.what, ch)
		}
	}
	if n, _, _ := f.obs.snapshot(); n != 0 {
		t.Errorf("header credentials made %d sessions", n)
	}
}

func basicAuth(u, p string) string {
	req, _ := http.NewRequest("GET", "/", nil)
	req.SetBasicAuth(u, p)
	return req.Header.Get("Authorization")
}

func TestSessionsExpire(t *testing.T) {
	f := newFixture(t, aliceConfig()+"") // idle 8h, lifetime 7d
	f.api.cfg.UI.Auth.Session.IdleTimeout = config.Duration(time.Hour)
	s := NewSessions(f.clk, f.obs, time.Hour, 3*time.Hour, 2)
	f.api.o.Sessions = s
	_, c := f.login()
	f.clk.Advance(59 * time.Minute)
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 200 {
		t.Fatalf("a session used within its idle timeout: %d", code)
	}
	f.clk.Advance(59 * time.Minute)
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 200 {
		t.Fatalf("a session used again within its idle timeout: %d", code)
	}
	f.clk.Advance(61 * time.Minute)
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 401 {
		t.Errorf("an idle session: %d, want 401", code)
	}
	_, c = f.login()
	for range 4 {
		f.clk.Advance(50 * time.Minute)
		f.do("GET", "/ui/api/session", "", nil, c)
	}
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 401 {
		t.Errorf("a session past its lifetime: %d, want 401", code)
	}
	// The cap: a third login ends the session used longest ago.
	_, c1 := f.login()
	f.clk.Advance(time.Minute)
	_, c2 := f.login()
	f.clk.Advance(time.Minute)
	f.do("GET", "/ui/api/session", "", nil, c1)
	_, c3 := f.login()
	for _, tc := range []struct {
		c    *http.Cookie
		code int
	}{{c1, 200}, {c2, 401}, {c3, 200}} {
		if code, _, _ := f.do("GET", "/ui/api/session", "", nil, tc.c); code != tc.code {
			t.Errorf("after the cap: %d, want %d", code, tc.code)
		}
	}
	_, ended, _ := f.obs.snapshot()
	if !slices.Equal(ended, []string{"idle", "lifetime", "capacity"}) {
		t.Errorf("ends %v, want idle, lifetime, capacity", ended)
	}
	// The sweep ends what expired without anyone asking.
	f.clk.Advance(2 * time.Hour)
	s.Sweep()
	if s.Len() != 0 {
		t.Errorf("%d sessions after the sweep", s.Len())
	}
}

func TestSessionsRunEndsExpiredSessions(t *testing.T) {
	obs := &recorder{}
	s := NewSessions(clock.Real{}, obs, 50*time.Millisecond, time.Hour, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	time.Sleep(10 * time.Millisecond) // the janitor waits with nothing to wait for
	s.Create("alice", config.RoleViewer, "")
	deadline := time.Now().Add(2 * time.Second)
	for s.Len() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n, ended, _ := obs.snapshot(); n != 0 || !slices.Equal(ended, []string{"idle"}) {
		t.Errorf("sessions %d, ended %v: the janitor didn't end the idle session", n, ended)
	}
}

func TestSecureCookie(t *testing.T) {
	f := newFixture(t, aliceConfig()+"")
	f.api.cfg.UI.Auth.Session.SecureCookie = config.SecureCookieAlways
	_, c := f.login()
	if c == nil || c.Name != secureCookieName || !c.Secure {
		t.Fatalf("secure_cookie: always: %+v", c)
	}
	// The browser sends it back under its own name.
	if code, _, _ := f.do("GET", "/ui/api/session", "", nil, c); code != 200 {
		t.Errorf("the __Secure- cookie isn't read: %d", code)
	}
}

func TestNoAuthAnswersOnlyOwnHosts(t *testing.T) {
	f := newFixture(t, "ui: { enabled: true, auth: none, allowed_hosts: [aigw.example.com] }\n")
	for _, tc := range []struct {
		host string
		code int
	}{
		{"127.0.0.1:8080", 200},
		{"[::1]:8080", 200},
		{"localhost", 200},
		{"ui.localhost:9", 200},
		{"aigw", 200},
		{"aigw.example.com", 200},
		{"AIGW.example.com.", 200},
		{"evil.example.com", 403},
		{"aigw.example.com.evil.example", 403},
	} {
		code, _, body := f.do("GET", "/ui/api/session", "", map[string]string{"Host": tc.host})
		if code != tc.code {
			t.Errorf("host %s: %d %s, want %d", tc.host, code, body, tc.code)
		}
		if code == 200 && !strings.Contains(body, `"via":"none"`) {
			t.Errorf("host %s: %s", tc.host, body)
		}
	}
	code, _, body := f.do("GET", "/ui/", "", map[string]string{"Host": "evil.example.com"})
	if code != 403 || !strings.Contains(body, "ui.allowed_hosts") {
		t.Errorf("the files for another host: %d %s", code, body)
	}
	if _, _, refused := f.obs.snapshot(); !slices.Equal(refused, []string{"unknown_host", "unknown_host", "unknown_host"}) {
		t.Errorf("refusals %v", refused)
	}
	// With auth: none, logging in is a no-op that says so.
	if code, cookies, body := f.do("POST", "/ui/api/login", `{"username":"x","password":"y"}`, jsonHeaders); code != 200 || len(cookies) != 0 || !strings.Contains(body, `"via":"none"`) {
		t.Errorf("login without auth: %d %v %s", code, cookies, body)
	}
	g := newFixture(t, "ui: { enabled: true, auth: none, allowed_hosts: ['*'] }\n")
	if code, _, _ := g.do("GET", "/ui/api/session", "", map[string]string{"Host": "anything.example.com"}); code != 200 {
		t.Errorf("allowed_hosts *: %d", code)
	}
}

func TestEveryResponseHasTheSecurityHeaders(t *testing.T) {
	f := newFixture(t, aliceConfig())
	for _, path := range []string{"/ui/", "/ui/api/session", "/ui/api/nothing"} {
		req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %v", path, resp.Header)
		}
		if path == "/ui/api/nothing" && resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", path, resp.StatusCode)
		}
	}
}
