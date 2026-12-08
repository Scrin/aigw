package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

type corsRecorder struct {
	observe.Nop
	mu  sync.Mutex
	got map[string]int
}

func (r *corsRecorder) CORS(kind, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got[kind+"/"+result]++
}

func corsServer(t *testing.T, mutate func(*config.Config)) (*httptest.Server, *corsRecorder) {
	t.Helper()
	cfg := config.Default()
	cfg.Headers.ForwardToClient = []string{"X-Backend-Node"}
	if mutate != nil {
		mutate(cfg)
	}
	rec := &corsRecorder{got: map[string]int{}}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) })
	s, err := New(Options{Config: cfg, Observer: rec, Routes: []Route{
		{Method: "POST", Path: "/v1/chat/completions", Handler: ok},
		{Method: "GET", Path: "/v1/models", Handler: ok},
		{Method: "GET", Path: "/v1/models/{id...}", Handler: ok},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, rec
}

func send(t *testing.T, srv *httptest.Server, method, path string, headers map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func preflight(origin, method, headers string) map[string]string {
	return map[string]string{"Origin": origin, "Access-Control-Request-Method": method, "Access-Control-Request-Headers": headers}
}

func TestCORSAnyOrigin(t *testing.T) {
	srv, rec := corsServer(t, nil)
	resp := send(t, srv, "OPTIONS", "/v1/chat/completions", preflight("https://chat.example.com", "POST", "authorization, content-type, x-stainless-os"))
	h := resp.Header
	if resp.StatusCode != 204 || h.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(h.Get("Access-Control-Allow-Methods"), "POST") ||
		h.Get("Access-Control-Allow-Headers") != "authorization, content-type, x-stainless-os" || h.Get("Access-Control-Max-Age") != "600" {
		t.Errorf("preflight: %d %v", resp.StatusCode, h)
	}
	if h.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("credentials allowed")
	}
	resp = send(t, srv, "OPTIONS", "/v1/models/ollama/gemma4:e2b", preflight("https://chat.example.com", "GET", ""))
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("preflight on a nested model path: %d", resp.StatusCode)
	}
	resp = send(t, srv, "GET", "/v1/models", map[string]string{"Origin": "https://chat.example.com"})
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "X-Trace-Id") ||
		!strings.Contains(resp.Header.Get("Access-Control-Expose-Headers"), "X-Backend-Node") {
		t.Errorf("request: %v", resp.Header)
	}
	if resp := send(t, srv, "GET", "/v1/models", nil); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS headers on a request without Origin")
	}
	if rec.got["preflight/allowed"] != 2 || rec.got["request/allowed"] != 1 {
		t.Errorf("decisions %v", rec.got)
	}
}

func TestCORSOriginList(t *testing.T) {
	srv, rec := corsServer(t, func(c *config.Config) {
		c.Server.CORS.AllowedOrigins = []string{"https://chat.example.com"}
		c.Server.CORS.AllowedHeaders = []string{"Authorization", "Content-Type"}
	})
	resp := send(t, srv, "OPTIONS", "/v1/chat/completions", preflight("https://CHAT.example.com", "POST", "authorization, x-other"))
	h := resp.Header
	if resp.StatusCode != 204 || h.Get("Access-Control-Allow-Origin") != "https://CHAT.example.com" || h.Get("Vary") != "Origin" ||
		h.Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" {
		t.Errorf("allowed origin: %d %v", resp.StatusCode, h)
	}
	if resp := send(t, srv, "OPTIONS", "/v1/chat/completions", preflight("https://evil.example.com", "POST", "")); resp.StatusCode != 403 ||
		resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("denied origin's preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := send(t, srv, "GET", "/v1/models", map[string]string{"Origin": "https://evil.example.com"}); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("a denied origin's request got CORS headers")
	}
	if rec.got["preflight/allowed"] != 1 || rec.got["preflight/denied"] != 1 || rec.got["request/denied"] != 1 {
		t.Errorf("decisions %v", rec.got)
	}
}

func TestCORSOffAndPlainOptions(t *testing.T) {
	srv, rec := corsServer(t, func(c *config.Config) { c.Server.CORS.AllowedOrigins = []string{} })
	resp := send(t, srv, "OPTIONS", "/v1/chat/completions", preflight("https://chat.example.com", "POST", "authorization"))
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "" || resp.Header.Get("Allow") == "" {
		t.Errorf("CORS off: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := send(t, srv, "GET", "/v1/models", map[string]string{"Origin": "https://chat.example.com"}); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS headers with CORS off")
	}
	srv2, _ := corsServer(t, nil)
	if resp := send(t, srv2, "OPTIONS", "/v1/models", nil); resp.StatusCode != 204 || resp.Header.Get("Allow") == "" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("OPTIONS without Origin: %d %v", resp.StatusCode, resp.Header)
	}
	if len(rec.got) != 0 {
		t.Errorf("decisions counted with CORS off: %v", rec.got)
	}
}

func TestCORSOnlyOnTheAPI(t *testing.T) {
	srv, _ := corsServer(t, nil)
	for _, path := range []string{"/metrics", "/healthz", "/readyz"} {
		resp := send(t, srv, "GET", path, map[string]string{"Origin": "https://evil.example.com"})
		if v := resp.Header.Get("Access-Control-Allow-Origin"); v != "" {
			t.Errorf("%s: CORS header %q", path, v)
		}
	}
	if resp := send(t, srv, "GET", "/v1/models", map[string]string{"Origin": "https://evil.example.com"}); resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("the API lost its CORS headers")
	}
}
