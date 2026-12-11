package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

type refusals struct {
	observe.Nop
	mu sync.Mutex
	by map[string]int
}

func (r *refusals) StoreRefused(surface string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.by == nil {
		r.by = map[string]int{}
	}
	r.by[surface]++
}

// TestStoreDownRefusesAllButTheUI: while the store is down, /metrics, unknown paths, the root for anything but a
// browser and API preflights get 503 with Retry-After, both probes fail whatever the readiness rule, and the web UI,
// with the root's redirect to it, stays. Once the store is back, everything answers as before.
func TestStoreDownRefusesAllButTheUI(t *testing.T) {
	var down atomic.Pointer[error]
	cfg := config.Default()
	cfg.UI.Enabled = true
	cfg.Server.Readiness = config.ReadyAlways
	cfg.Store.PingInterval = config.Duration(2500 * time.Millisecond) // Retry-After rounds up to 3
	cfg.Metrics.Auth.None = true
	obs := &refusals{}
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ui:"+r.URL.Path) })
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) })
	s, err := New(Options{
		Config: cfg, Observer: obs, Metrics: ok, Ready: func() bool { return true },
		StoreErr: func() error {
			if e := down.Load(); e != nil {
				return *e
			}
			return nil
		},
		Routes: []Route{{Method: "POST", Path: "/v1/chat/completions", Handler: ok}},
		UI: &UI{Routes: []UIRoute{
			{Path: "/", Handler: page, Files: true},
			{Method: "GET", Path: "/api/session", Handler: ok},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	preflight := func() int {
		req, _ := http.NewRequest("OPTIONS", srv.URL+"/v1/chat/completions", nil)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := noRedirects.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	browser := map[string]string{"Sec-Fetch-Mode": "navigate"}

	for path, want := range map[string]int{"/metrics": 200, "/healthz": 200, "/readyz": 200, "/nowhere": 404, "/": 404} {
		if resp, _ := get(t, srv.URL+path, nil); resp.StatusCode != want {
			t.Errorf("%s with the store up: %d, want %d", path, resp.StatusCode, want)
		}
	}

	e := errors.New("aigw's store is unavailable: disk full")
	down.Store(&e)
	for path, want := range map[string]int{"/metrics": 503, "/nowhere": 503, "/": 503} {
		resp, body := get(t, srv.URL+path, nil)
		if resp.StatusCode != want || resp.Header.Get("Retry-After") != "3" || !strings.Contains(body, "store is unavailable") {
			t.Errorf("%s with the store down: %d, Retry-After %q, %q", path, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
	}
	for path, want := range map[string]string{"/healthz": "unhealthy\n", "/readyz": "not ready\n"} {
		if resp, body := get(t, srv.URL+path, nil); resp.StatusCode != 503 || body != want {
			t.Errorf("%s with the store down: %d %q", path, resp.StatusCode, body)
		}
	}
	if c := preflight(); c != 503 {
		t.Errorf("a preflight with the store down: %d", c)
	}
	if resp, body := get(t, srv.URL+"/ui/", nil); resp.StatusCode != 200 || body != "ui:/ui/" {
		t.Errorf("the UI with the store down: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get(t, srv.URL+"/ui/api/session", nil); resp.StatusCode != 200 {
		t.Errorf("the UI's API with the store down: %d", resp.StatusCode)
	}
	if resp, _ := get(t, srv.URL+"/", browser); resp.StatusCode != 307 {
		t.Errorf("a browser at the root with the store down: %d", resp.StatusCode)
	}
	obs.mu.Lock()
	if obs.by["metrics"] != 1 || obs.by["other"] != 2 || obs.by["api"] != 1 {
		t.Errorf("refusals counted %v", obs.by)
	}
	obs.mu.Unlock()

	down.Store(nil)
	for path, want := range map[string]int{"/metrics": 200, "/healthz": 200, "/readyz": 200, "/nowhere": 404} {
		if resp, _ := get(t, srv.URL+path, nil); resp.StatusCode != want {
			t.Errorf("%s with the store back: %d, want %d", path, resp.StatusCode, want)
		}
	}
	if c := preflight(); c == 503 {
		t.Error("a preflight with the store back: 503")
	}
}

func TestStoreRetryAfter(t *testing.T) {
	cfg := config.Default()
	for ms, want := range map[int64]string{100: "1", 5000: "5", 5001: "6"} {
		cfg.Store.PingInterval = config.Duration(time.Duration(ms) * time.Millisecond)
		if got := StoreRetryAfter(cfg); got != want {
			t.Errorf("ping_interval %dms: Retry-After %s, want %s", ms, got, want)
		}
	}
}
