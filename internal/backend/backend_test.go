package backend

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
)

func TestErrorClass(t *testing.T) {
	bg := context.Background()
	expired, cancel := context.WithTimeout(bg, 0)
	defer cancel()
	cancelled, cancel2 := context.WithCancel(bg)
	cancel2()
	cases := []struct {
		ctx  context.Context
		err  error
		want string
	}{
		{bg, &net.OpError{Op: "dial", Err: errors.New("refused")}, "connect_error"},
		{bg, &net.DNSError{Err: "no such host"}, "connect_error"},
		{bg, io.ErrUnexpectedEOF, "connection_lost"},
		{expired, errors.New("whatever"), "timeout"},
		{cancelled, errors.New("whatever"), "cancelled"},
		{bg, context.DeadlineExceeded, "timeout"},
	}
	for _, c := range cases {
		if got := ErrorClass(c.ctx, c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}

func TestFilter(t *testing.T) {
	models := []api.ModelInfo{{ID: "gemma4:e2b"}, {ID: "gemma4:27b"}, {ID: "Qwen/Qwen3-8B"}, {ID: "nomic-embed"}}
	ids := func(ms []api.ModelInfo) (out []string) {
		for _, m := range ms {
			out = append(out, m.ID)
		}
		return out
	}
	if got := ids(Filter(models, nil, nil)); len(got) != 4 {
		t.Errorf("no patterns: %v", got)
	}
	if got := ids(Filter(models, []string{"gemma4:*", "Qwen/*"}, []string{"*27b"})); len(got) != 2 || got[0] != "gemma4:e2b" || got[1] != "Qwen/Qwen3-8B" {
		t.Errorf("filtered %v", got)
	}
	if got := ids(Filter(models, []string{"Qwen*"}, nil)); len(got) != 1 {
		t.Errorf("a prefix pattern across '/': %v", got)
	}
}

func testConfig(t *testing.T, backends string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
` + backends))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestReadiness(t *testing.T) {
	cfg := testConfig(t, `
  - name: a
    apis: { openai: { base_url: "http://a.example.com/v1" } }
  - name: b
    apis: { openai: { base_url: "http://b.example.com/v1" } }
`)
	r := NewRegistry(cfg)
	if r.Ready(config.ReadyAnyBackend) || r.Ready(config.ReadyAllBackends) || !r.Ready(config.ReadyAlways) {
		t.Error("before any poll")
	}
	r.Update("a", []api.ModelInfo{{ID: "m"}}, true, time.Now())
	if !r.Ready(config.ReadyAnyBackend) || r.Ready(config.ReadyAllBackends) {
		t.Error("after one backend")
	}
	_, ch := r.Update("a", nil, false, time.Now())
	if !ch.WentDown {
		t.Error("a failed poll after a good one should mark the backend down")
	}
	st, _ := r.Get("a")
	if !st.Ready || st.Up || !st.Has("m") {
		t.Errorf("the last good list should survive a failed poll: %+v", st)
	}
	_, ch = r.Update("a", []api.ModelInfo{{ID: "m"}, {ID: "n"}}, true, time.Now())
	if !ch.CameBack || ch.Added != 1 {
		t.Errorf("%+v", ch)
	}
}

func TestClientRequest(t *testing.T) {
	cfg := testConfig(t, `
  - name: a
    apis: { openai: { base_url: "https://a.example.com:8443/v1/" } }
    headers: { forward_to_backend: [X-Tenant] }
`)
	b, err := New(cfg, &cfg.Backends[0], Secrets{Authorization: "Bearer s", Set: map[string]string{"X-Fixed": "f"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host, port := b.ServerAddress("openai"); host != "a.example.com" || port != 8443 {
		t.Errorf("%s:%d", host, port)
	}
	if u := b.URL("openai", "/chat/completions"); u != "https://a.example.com:8443/v1/chat/completions" {
		t.Error(u)
	}
	client := http.Header{"Authorization": {"Bearer client"}, "X-Tenant": {"t"}, "X-Other": {"o"}, "User-Agent": {"ua"}}
	req, err := b.NewRequest(context.Background(), "POST", b.URL("openai", "/x"), []byte("{}"), client)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"Authorization": "Bearer s", "X-Tenant": "t", "X-Other": "", "User-Agent": "ua", "X-Fixed": "f", "Content-Type": "application/json"} {
		if got := req.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

// TestServes: a backend's filter bounds what it serves in every mode, a forwarded name included, and a poll keeps the
// filter on the state it publishes.
func TestServes(t *testing.T) {
	cfg := testConfig(t, `
  - name: plain
    apis: { openai: { base_url: "http://plain.example.com/v1" } }
    discovery: { exclude: ["*-base"] }
  - name: fwd
    apis: { openai: { base_url: "http://fwd.example.com/v1" } }
    discovery: { include: ["gemma*"], exclude: ["*-base"], unknown_models: forward }
  - name: static
    apis: { openai: { base_url: "http://static.example.com/v1" } }
    discovery: { enabled: false, models: [m1], exclude: ["*-base"], unknown_models: forward }
`)
	r := NewRegistry(cfg)
	r.Update("plain", Filter([]api.ModelInfo{{ID: "a"}, {ID: "a-base"}}, nil, []string{"*-base"}), true, time.Now())
	r.Update("fwd", []api.ModelInfo{{ID: "gemma4"}}, true, time.Now())
	for _, tc := range []struct {
		backend, model string
		want           bool
	}{
		{"plain", "a", true},
		{"plain", "a-base", false},
		{"plain", "unlisted", false},
		{"fwd", "gemma4", true},
		{"fwd", "gemma3", true},
		{"fwd", "gemma3-base", false},
		{"fwd", "llama3", false},
		{"static", "m1", true},
		{"static", "anything", true},
		{"static", "anything-base", false},
	} {
		st, _ := r.Get(tc.backend)
		if got := st.Serves(tc.model); got != tc.want {
			t.Errorf("%s serves %s: %v", tc.backend, tc.model, got)
		}
	}
	if st, _ := r.Get("fwd"); len(st.Include) != 1 || len(st.Exclude) != 1 {
		t.Errorf("a poll lost the filter: %+v", st)
	}
}
