package server

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

type methodRecorder struct {
	observe.Nop
	mu      sync.Mutex
	methods map[string]int
}

func (r *methodRecorder) HTTPRequest(method, _ string, _ int, _ time.Duration, _, _ int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.methods[method]++
}

func TestUnknownMethodsAreOther(t *testing.T) {
	rec := &methodRecorder{methods: map[string]int{}}
	s, err := New(Options{Config: config.Default(), Observer: rec, Routes: []Route{
		{Method: "GET", Path: "/v1/models", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	// Anyone can send any token as a method, before authentication: each would otherwise become a new series.
	for _, m := range []string{"GET", "BREW", "PROPFIND", "X123", "get"} {
		send(t, srv, m, "/v1/models", nil)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.methods["GET"] != 1 || rec.methods[Other] != 4 || len(rec.methods) != 2 {
		t.Errorf("methods recorded: %v", rec.methods)
	}
	for _, m := range Methods {
		if Method(m) != m {
			t.Errorf("%s isn't kept", m)
		}
	}
}
