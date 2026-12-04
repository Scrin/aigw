package backend

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/config"
)

func TestResolveSecrets(t *testing.T) {
	cfg, err := config.Parse([]byte(`
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends:
  - name: a
    apis: { openai: { base_url: "http://a.example.com/v1" } }
    auth: { bearer: { token_file: /tok } }
    headers: { set: { x-tenant: { value_env: TENANT } } }
  - name: b
    apis: { openai: { base_url: "http://b.example.com/v1" } }
    auth: { basic: { username: u, password_env: PW } }
  - name: c
    apis: { openai: { base_url: "http://c.example.com/v1" } }
`))
	if err != nil {
		t.Fatal(err)
	}
	env := config.Env{
		Getenv: func(k string) string { return map[string]string{"TENANT": "t1", "PW": "p:w"}[k] },
		ReadFile: func(p string) ([]byte, error) {
			if p == "/tok" {
				return []byte("abc\n"), nil
			}
			return nil, os.ErrNotExist
		},
	}
	s, err := ResolveSecrets(cfg, env)
	if err != nil {
		t.Fatal(err)
	}
	if s["a"].Authorization != "Bearer abc" || s["a"].Set["X-Tenant"] != "t1" {
		t.Errorf("a: %+v", s["a"])
	}
	if s["b"].Authorization != "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p:w")) {
		t.Errorf("b: %+v", s["b"])
	}
	if s["c"].Authorization != "" {
		t.Errorf("c: %+v", s["c"])
	}
	env.Getenv = func(string) string { return "" }
	if _, err := ResolveSecrets(cfg, env); err == nil || !strings.Contains(err.Error(), "TENANT") || !strings.Contains(err.Error(), "PW") {
		t.Errorf("missing secrets: %v", err)
	}
}
