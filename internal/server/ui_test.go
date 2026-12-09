package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
)

func uiServer(t *testing.T, mutate func(*config.Config), onShutdown func()) (*Server, *httptest.Server) {
	t.Helper()
	cfg := config.Default()
	cfg.UI.Enabled = true
	if mutate != nil {
		mutate(cfg)
	}
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ui:"+r.URL.Path) })
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) })
	s, err := New(Options{
		Config: cfg, Routes: []Route{{Method: "GET", Path: "/v1/models", Handler: ok}},
		UI: &UI{Routes: []UIRoute{
			{Path: "/", Handler: page, Files: true},
			{Method: "GET", Path: "/api/session", Handler: ok},
		}, OnShutdown: onShutdown},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return s, srv
}

// noRedirects is a client that shows redirects instead of following them.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func get(t *testing.T, url string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestUIIsMountedWithoutCORS(t *testing.T) {
	_, srv := uiServer(t, func(c *config.Config) { c.Server.BasePath = "/gw" }, nil)
	evil := map[string]string{"Origin": "https://evil.example.com"}
	for path, want := range map[string]string{"/gw/ui/": "ui:/gw/ui/", "/gw/ui/requests/r1": "ui:/gw/ui/requests/r1", "/gw/ui/api/session": "{}"} {
		resp, body := get(t, srv.URL+path, evil)
		if resp.StatusCode != 200 || body != want {
			t.Errorf("%s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
		if v := resp.Header.Get("Access-Control-Allow-Origin"); v != "" {
			t.Errorf("%s: CORS header %q on the UI", path, v)
		}
	}
	if resp := send(t, srv, "OPTIONS", "/gw/ui/api/session", preflight("https://evil.example.com", "GET", "")); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("a preflight to the UI was answered")
	}
	if resp, _ := get(t, srv.URL+"/gw/ui", nil); resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/gw/ui/" {
		t.Errorf("the mount without its slash: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get(t, srv.URL+"/gw/v1/models", evil); resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("the API lost its CORS headers")
	}
}

func TestRootRedirectsBrowsersOnly(t *testing.T) {
	plain, _ := corsServer(t, nil) // no UI: the 404 as it always was
	resp, notFoundBody := get(t, plain.URL+"/", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("the root without the UI: %d", resp.StatusCode)
	}
	_, srv := uiServer(t, nil, nil)
	for _, tc := range []struct {
		what    string
		headers map[string]string
		code    int
	}{
		{"a browser loading a page", map[string]string{"Sec-Fetch-Mode": "navigate", "Accept": "text/html,*/*;q=0.8"}, 307},
		{"a browser without Fetch Metadata", map[string]string{"Accept": "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8"}, 307},
		{"curl", map[string]string{"Accept": "*/*"}, 404},
		{"an SDK", map[string]string{"Accept": "application/json"}, 404},
		{"nothing", nil, 404},
		{"html refused", map[string]string{"Accept": "text/html;q=0, */*"}, 404},
		{"a page's fetch", map[string]string{"Sec-Fetch-Mode": "cors", "Accept": "*/*"}, 404},
	} {
		resp, body := get(t, srv.URL+"/", tc.headers)
		if resp.StatusCode != tc.code {
			t.Errorf("%s: %d, want %d", tc.what, resp.StatusCode, tc.code)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(resp.Header.Get("Vary"), "Sec-Fetch-Mode") {
			t.Errorf("%s: cacheable: %v", tc.what, resp.Header)
		}
		switch tc.code {
		case 307:
			if resp.Header.Get("Location") != "/ui/" {
				t.Errorf("%s: Location %q", tc.what, resp.Header.Get("Location"))
			}
		case 404:
			if body != notFoundBody {
				t.Errorf("%s: %q, want today's 404 %q", tc.what, body, notFoundBody)
			}
		}
	}
	if resp, _ := get(t, srv.URL+"/elsewhere", map[string]string{"Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 404 {
		t.Errorf("another path: %d, want 404", resp.StatusCode)
	}
	_, base := uiServer(t, func(c *config.Config) { c.Server.BasePath = "/gw" }, nil)
	if resp, _ := get(t, base.URL+"/gw/", map[string]string{"Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 307 || resp.Header.Get("Location") != "/gw/ui/" {
		t.Errorf("under a base path: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get(t, base.URL+"/", map[string]string{"Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 404 {
		t.Errorf("outside the base path: %d, want 404", resp.StatusCode)
	}
	_, off := uiServer(t, func(c *config.Config) { c.UI.RootRedirect = false }, nil)
	if resp, _ := get(t, off.URL+"/", map[string]string{"Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 404 {
		t.Errorf("root_redirect: false: %d, want 404", resp.StatusCode)
	}
	req, _ := http.NewRequest("HEAD", srv.URL+"/", nil)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	if resp, err := noRedirects.Do(req); err != nil || resp.StatusCode != 307 {
		t.Errorf("HEAD: %v %v", resp, err)
	}
}

func TestUIListener(t *testing.T) {
	var ended atomic.Int32
	s, apiSrv := uiServer(t, func(c *config.Config) {
		c.Server.Listen = "127.0.0.1:0"
		c.UI.Listen = "127.0.0.1:0"
	}, func() { ended.Add(1) })
	// On the API listener: no UI, and the root is the 404 for everyone, browsers too.
	if resp, _ := get(t, apiSrv.URL+"/ui/", nil); resp.StatusCode != 404 {
		t.Errorf("the UI on the API listener: %d", resp.StatusCode)
	}
	if resp, _ := get(t, apiSrv.URL+"/", map[string]string{"Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 404 {
		t.Errorf("the API listener's root with the UI elsewhere: %d, want 404", resp.StatusCode)
	}
	ctx, cancel := context.WithCancel(context.Background())
	addrs := make(chan Addrs, 1)
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, func(a Addrs) { addrs <- a }) }()
	var a Addrs
	select {
	case a = <-addrs:
	case err := <-done:
		t.Fatal(err)
	}
	ui := "http://" + a.UI
	if resp, body := get(t, ui+"/ui/requests", nil); resp.StatusCode != 200 || body != "ui:/ui/requests" {
		t.Errorf("the UI on its listener: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get(t, ui+"/", nil); resp.StatusCode != 307 || resp.Header.Get("Location") != "/ui/" {
		t.Errorf("its root: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := get(t, ui+"/v1/models", nil); resp.StatusCode != 404 || !strings.Contains(body, "web UI under /ui/") {
		t.Errorf("the API on the UI listener: %d %q", resp.StatusCode, body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("didn't stop")
	}
	if ended.Load() != 1 {
		t.Errorf("OnShutdown ran %d times, want once", ended.Load())
	}
}

func TestScheme(t *testing.T) {
	cfg := config.Default()
	cfg.Server.TrustedProxies = []string{"10.0.0.0/8"}
	s, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ remote, proto, want string }{
		{"10.1.2.3:1", "https", "https"},
		{"10.1.2.3:1", "HTTPS, http", "https"},
		{"10.1.2.3:1", "http", "http"},
		{"10.1.2.3:1", "", "http"},
		{"203.0.113.5:1", "https", "http"}, // not a trusted proxy: its header is ignored
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.proto != "" {
			r.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		if got := s.scheme(r); got != tc.want {
			t.Errorf("%s with %q: %s, want %s", tc.remote, tc.proto, got, tc.want)
		}
	}
}
