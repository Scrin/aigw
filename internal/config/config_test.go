package config

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const minimal = `
clients:
  - name: laptop
    bearer_token_hashes: ["sha256:` + "3b1f0000000000000000000000000000000000000000000000000000000000aa" + `"]
metrics:
  auth:
    bearer_token_hashes: ["sha256:` + "9c0e0000000000000000000000000000000000000000000000000000000000bb" + `"]
backends:
  - name: ollama
    apis:
      openai: { base_url: http://ollama.example.com:11434/v1 }
`

func mustParse(t *testing.T, s string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

func parseErr(t *testing.T, s string) string {
	t.Helper()
	_, err := Parse([]byte(s))
	if err == nil {
		t.Fatal("expected an error")
	}
	return err.Error()
}

func TestMinimalTakesDefaults(t *testing.T) {
	cfg := mustParse(t, minimal)
	if cfg.Server.Listen != ":8080" || cfg.Server.MaxRequestBody != 32<<20 || !cfg.Server.TraceHeaders.XTraceID {
		t.Errorf("server defaults lost: %+v", cfg.Server)
	}
	s := cfg.Settings(&cfg.Backends[0])
	if s.RequestTimeout != 10*time.Minute || s.RetryMax != 3 || !s.DiscoveryEnabled || s.DiscoveryInterval != time.Minute {
		t.Errorf("backend settings: %+v", s)
	}
	if !cfg.Routing.RewriteResponseModel || cfg.Logging.Level != "info" || !cfg.Logging.RequestLine {
		t.Error("defaults lost")
	}
}

func TestPartialBlockKeepsOtherDefaults(t *testing.T) {
	cfg := mustParse(t, minimal+`
timeouts: { request: 20m }
server: { listen: ":9000" }
`)
	if cfg.Timeouts.Request.D() != 20*time.Minute || cfg.Timeouts.Connect.D() != 10*time.Second {
		t.Errorf("timeouts: %+v %+v", cfg.Timeouts.Request, cfg.Timeouts.Connect)
	}
	if cfg.Server.Listen != ":9000" || cfg.Server.ShutdownGrace.D() != 30*time.Second {
		t.Errorf("server: %+v", cfg.Server)
	}
}

func TestBackendOverridesInherit(t *testing.T) {
	cfg := mustParse(t, strings.Replace(minimal, "    apis:", "    timeouts: { request: 20m }\n    retries: { max: 1 }\n    apis:", 1))
	s := cfg.Settings(&cfg.Backends[0])
	if s.RequestTimeout != 20*time.Minute || s.ConnectTimeout != 10*time.Second || s.RetryMax != 1 || s.RetryInitial != 500*time.Millisecond {
		t.Errorf("merged: %+v", s)
	}
}

func TestUnknownKeysRejected(t *testing.T) {
	for _, extra := range []string{
		"nonsense: 1\n",
		"server: { lisen: ':80' }\n",
		"metrics:\n  auth:\n    bearer_token_hash: x\n",
		"telemetry:\n  traces:\n    sampler: { kind: always_on }\n",
	} {
		_, err := Parse([]byte(minimal + extra))
		if err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
	msg := parseErr(t, strings.Replace(minimal, "    apis:", "    bogus: true\n    apis:", 1))
	if !strings.Contains(msg, "bogus") {
		t.Errorf("error doesn't name the key: %s", msg)
	}
}

func TestMetricsAuthNone(t *testing.T) {
	s := strings.Replace(minimal, "metrics:\n  auth:\n    bearer_token_hashes: [\"sha256:9c0e0000000000000000000000000000000000000000000000000000000000bb\"]", "metrics:\n  auth: none", 1)
	cfg := mustParse(t, s)
	if !cfg.Metrics.Auth.None {
		t.Error("auth: none not read")
	}
	msg := parseErr(t, strings.Replace(s, "auth: none", "auth: open", 1))
	if !strings.Contains(msg, "none") {
		t.Error(msg)
	}
	noAuth := strings.Replace(s, "metrics:\n  auth: none\n", "", 1)
	if msg := parseErr(t, noAuth); !strings.Contains(msg, "metrics.auth") {
		t.Error(msg)
	}
}

func TestEmptyBackendListIsAnError(t *testing.T) {
	s := strings.Replace(minimal, "  - name: laptop\n", "  - name: laptop\n    backends: []\n", 1)
	if msg := parseErr(t, s); !strings.Contains(msg, "clients[laptop].backends") {
		t.Error(msg)
	}
	s = strings.Replace(minimal, "  - name: laptop\n", "  - name: laptop\n    backends: [nope]\n", 1)
	if msg := parseErr(t, s); !strings.Contains(msg, `no backend is named "nope"`) {
		t.Error(msg)
	}
}

func TestAnonymousClientMayHaveNoCredentials(t *testing.T) {
	s := strings.Replace(minimal, "metrics:", "  - name: guest\n    backends: [ollama]\nmetrics:", 1) + "auth:\n  anonymous: { client: guest }\n"
	cfg := mustParse(t, s)
	if cfg.AnonymousClient() != "guest" {
		t.Error("anonymous client not read")
	}
	without := strings.Replace(s, "auth:\n  anonymous: { client: guest }\n", "", 1)
	if msg := parseErr(t, without); !strings.Contains(msg, "clients[guest]: has no credential") {
		t.Error(msg)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := map[string]string{
		"server:\n  base_path: aigw/\n":                                                         "server.base_path",
		"server:\n  trusted_proxies: [nonsense]\n":                                              "server.trusted_proxies[0]",
		"server:\n  readiness: sometimes\n":                                                     "server.readiness",
		"retries:\n  max: -1\n":                                                                 "retries.max",
		"retries:\n  initial_backoff: 20s\n":                                                    "initial_backoff (20s) is more than max_backoff",
		"retries:\n  on_status: [200]\n":                                                        "retries.on_status[0]",
		"headers:\n  forward_to_backend: [Authorization]\n":                                     "managed by aigw",
		"routing:\n  default_backend: nope\n":                                                   "routing.default_backend",
		"streaming:\n  forward_usage: sometimes\n":                                              "streaming.forward_usage",
		"metrics:\n  buckets: { duration: [1, 0.5] }\n":                                         "increasing",
		"metrics:\n  listen: \":8080\"\n":                                                       "metrics.listen",
		"telemetry:\n  capture_content: everything\n":                                           "telemetry.capture_content",
		"telemetry:\n  traces:\n    sampler: { ratio: 2 }\n":                                    "sampler.ratio",
		"telemetry:\n  otlp: { protocol: thrift }\n":                                            "telemetry.otlp.protocol",
		"telemetry:\n  logs: { details_events: some }\n":                                        "details_events",
		"logging:\n  level: loud\n":                                                             "logging",
		"logging:\n  levels: { nowhere: debug }\n":                                              "unknown component",
		"logging:\n  format: xml\n":                                                             "logging.format",
		"auth:\n  anonymous: { client: nobody }\n":                                              "auth.anonymous.client",
		"auth:\n  realm: 'a\"b'\n":                                                              "auth.realm",
		"telemetry:\n  traces:\n    batch: { max_queue_size: 10, max_export_batch_size: 20 }\n": "max_export_batch_size",
	}
	for extra, want := range cases {
		doc := minimal + extra
		if rest, ok := strings.CutPrefix(extra, "metrics:\n"); ok {
			doc = strings.Replace(minimal, "metrics:\n", "metrics:\n"+rest, 1)
		}
		msg := parseErr(t, doc)
		if !strings.Contains(msg, want) {
			t.Errorf("%q: error %q doesn't mention %q", extra, msg, want)
		}
	}
}

func TestBackendValidation(t *testing.T) {
	base := strings.Replace(minimal, "backends:\n  - name: ollama\n    apis:\n      openai: { base_url: http://ollama.example.com:11434/v1 }\n", "", 1)
	cases := map[string]string{
		"  - name: Bad\n    apis: { openai: { base_url: http://x.example.com } }\n": "lowercase",
		"  - name: b\n    apis: { gemini: { base_url: http://x.example.com } }\n":   "unknown API",
		"  - name: b\n    apis: { openai: { base_url: ftp://x.example.com } }\n":    "http or https URL",
		"  - name: b\n    apis: {}\n": "name at least one API",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    auth: {}\n":                                                          "exactly one of bearer or basic",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    auth: { bearer: {} }\n":                                              "token_file or token_env",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    discovery: { enabled: false }\n":                                     "list the backend's models",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    discovery: { models: [m] }\n":                                        "needs enabled: false",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    discovery: { include: ['['] }\n":                                     "valid glob",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    headers: { set: { Host: { value_env: X } } }\n":                      "managed by aigw",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    headers: { set: { X-A: {} } }\n":                                     "value_file or value_env",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n    tls: { cert_file: c }\n":                                             "go together",
		"  - name: b\n    apis: { openai: { base_url: http://x.example.com } }\n  - name: b\n    apis: { openai: { base_url: http://y.example.com } }\n": "two backends",
	}
	for b, want := range cases {
		msg := parseErr(t, base+"backends:\n"+b)
		if !strings.Contains(msg, want) {
			t.Errorf("%q: error %q doesn't mention %q", b, msg, want)
		}
	}
}

func TestClientValidation(t *testing.T) {
	dup := strings.Replace(minimal, "metrics:", "  - name: laptop\n    bearer_token_hashes: [\"sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa\"]\nmetrics:", 1)
	msg := parseErr(t, dup)
	if !strings.Contains(msg, "two clients") || !strings.Contains(msg, "same token hash") {
		t.Error(msg)
	}
	bad := strings.Replace(minimal, `"sha256:3b1f`, `"md5:3b1f`, 1)
	if msg := parseErr(t, bad); !strings.Contains(msg, "aigw token") {
		t.Error(msg)
	}
	basic := strings.Replace(minimal, "    bearer_token_hashes: [\"sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa\"]\n", "    basic: { username: u, password_hash: plain }\n", 1)
	if msg := parseErr(t, basic); !strings.Contains(msg, "argon2id") {
		t.Error(msg)
	}
}

func TestByteSize(t *testing.T) {
	for in, want := range map[string]ByteSize{"32MiB": 32 << 20, "64KiB": 64 << 10, "1GB": 1e9, "1024": 1024, "2M": 2 << 20} {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("%s: %d, %v", in, got, err)
		}
	}
	if _, err := ParseByteSize("lots"); err == nil {
		t.Error("accepted lots")
	}
	if ByteSize(64<<10).String() != "64KiB" || ByteSize(1000).String() != "1000" {
		t.Error("String")
	}
}

func TestResolvePath(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	if ResolvePath("a.yaml", env("b.yaml")) != "a.yaml" || ResolvePath("", env("b.yaml")) != "b.yaml" || ResolvePath("", env("")) != DefaultPath {
		t.Error("precedence")
	}
}

func TestSecret(t *testing.T) {
	e := Env{
		Getenv: func(k string) string { return map[string]string{"TOKEN": "t0k"}[k] },
		ReadFile: func(p string) ([]byte, error) {
			if p == "/secret" {
				return []byte("s3cret\n"), nil
			}
			return nil, os.ErrNotExist
		},
	}
	if v, err := e.Secret("/secret", ""); err != nil || v != "s3cret" {
		t.Errorf("file: %q %v", v, err)
	}
	if v, err := e.Secret("", "TOKEN"); err != nil || v != "t0k" {
		t.Errorf("env: %q %v", v, err)
	}
	if _, err := e.Secret("", "MISSING"); err == nil {
		t.Error("missing env accepted")
	}
	if _, err := e.Secret("/nope", ""); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
}

func TestHeadersMerge(t *testing.T) {
	cfg := mustParse(t, minimal+"headers: { forward_to_backend: [x-tenant] }\n")
	cfg.Backends[0].Headers.ForwardToBackend = []string{"X-Tenant", "x-other"}
	s := cfg.Settings(&cfg.Backends[0])
	if strings.Join(s.ForwardToBackend, ",") != "X-Tenant,X-Other" {
		t.Error(s.ForwardToBackend)
	}
}

func TestCORSSettings(t *testing.T) {
	cfg := mustParse(t, minimal)
	if len(cfg.Server.CORS.AllowedOrigins) != 1 || cfg.Server.CORS.AllowedOrigins[0] != "*" || cfg.Server.CORS.MaxAge.D() != 10*time.Minute {
		t.Errorf("defaults: %+v", cfg.Server.CORS)
	}
	off := mustParse(t, minimal+"server: { cors: { allowed_origins: [] } }\n")
	if off.Server.CORS.AllowedOrigins == nil || len(off.Server.CORS.AllowedOrigins) != 0 {
		t.Errorf("an empty list should turn CORS off: %#v", off.Server.CORS.AllowedOrigins)
	}
	for extra, want := range map[string]string{
		"server: { cors: { allowed_origins: [chat.example.com] } }\n":               "server.cors.allowed_origins[0]",
		"server: { cors: { allowed_origins: ['https://chat.example.com/app'] } }\n": "server.cors.allowed_origins[0]",
		"server: { cors: { allowed_headers: ['bad header'] } }\n":                   "server.cors.allowed_headers[0]",
	} {
		if msg := parseErr(t, minimal+extra); !strings.Contains(msg, want) {
			t.Errorf("%q: %s", extra, msg)
		}
	}
}

func TestAliases(t *testing.T) {
	const backends = `
  - name: vllm
    apis: { openai: { base_url: "http://vllm.example.com/v1" } }
    discovery: { include: ["Qwen/*"], exclude: ["Qwen/*-base"] }
  - name: legacy
    apis: { openai: { base_url: "http://legacy.example.com/v1" } }
    discovery: { enabled: false, models: [m1] }
  - name: open
    apis: { openai: { base_url: "http://open.example.com/v1" } }
    discovery: { exclude: [blocked*], unknown_models: forward }
`
	base := minimal + backends
	cfg := mustParse(t, base+`aliases:
  - { name: chat, target: ollama/gemma4:e2b }
  - { name: gpt-4o-mini, target: vllm/Qwen/Qwen3-8B }
  - { name: openai/gpt-4o, target: legacy/m1 }
  - { name: anything, target: open/not-listed }
`)
	if len(cfg.Aliases) != 4 || !cfg.Metrics.Labels.Alias {
		t.Fatalf("aliases %+v, labels %+v", cfg.Aliases, cfg.Metrics.Labels)
	}
	if b, m, ok := cfg.Aliases[1].Split(); !ok || b != "vllm" || m != "Qwen/Qwen3-8B" {
		t.Errorf("split on the first '/': %q %q %v", b, m, ok)
	}
	if !mustParse(t, minimal).Metrics.Labels.Alias {
		t.Error("metrics.labels.alias defaults to true")
	}
	for alias, want := range map[string]string{
		"{ name: '', target: ollama/x }":                                         `aliases[0].name: is empty`,
		"{ name: ' chat', target: ollama/x }":                                    `has whitespace at its start or end`,
		"{ name: \"a\\tb\", target: ollama/x }":                                  `holds a control character`,
		"{ name: ollama/fast, target: ollama/x }":                                `would hide backend ollama's models: pick a name that doesn't start with "ollama/"`,
		"{ name: chat, target: gemma4 }":                                         `aliases[chat].target: "gemma4" isn't <backend>/<model>`,
		"{ name: chat, target: ollama/ }":                                        `isn't <backend>/<model>`,
		"{ name: chat, target: olama/x }":                                        `aliases[chat].target: backend "olama" isn't configured`,
		"{ name: chat, target: legacy/m2 }":                                      `backend legacy doesn't list "m2" (discovery.models) and doesn't forward unknown models`,
		"{ name: chat, target: vllm/Llama-3 }":                                   `backend vllm's discovery filter (include/exclude) leaves out "Llama-3"`,
		"{ name: chat, target: vllm/Qwen/Qwen3-8B-base }":                        `leaves out "Qwen/Qwen3-8B-base"`,
		"{ name: chat, target: open/blocked-1 }":                                 `backend open's discovery filter (include/exclude) leaves out "blocked-1"`,
		"{ name: chat }":                                                         `aliases[chat].target: "" isn't <backend>/<model>`,
		"{ name: chat, target: ollama/a }\n  - { name: chat, target: ollama/b }": `alias "chat" is defined twice (aliases[0] and aliases[1])`,
	} {
		if msg := parseErr(t, base+"aliases:\n  - "+alias+"\n"); !strings.Contains(msg, want) {
			t.Errorf("%s:\n  got  %s\n  want %s", alias, msg, want)
		}
	}
	// A name starting with something that isn't a backend is fine, and an alias may name another alias's name only
	// as its own: a target always starts with a backend.
	mustParse(t, base+"aliases: [{ name: nobackend/x, target: ollama/x }]\n")
	off := mustParse(t, strings.Replace(base, "metrics:\n", "metrics:\n  labels: { alias: false }\n", 1))
	if off.Metrics.Labels.Alias || !off.Metrics.Labels.Client || !off.Metrics.Labels.Model {
		t.Errorf("turning the alias label off keeps the others: %+v", off.Metrics.Labels)
	}
}

func TestCosts(t *testing.T) {
	cfg := mustParse(t, minimal)
	if !cfg.Costs.Enabled || !cfg.Costs.Responses || cfg.Costs.Currency != "USD" || len(cfg.Metrics.Buckets.Cost) == 0 {
		t.Errorf("defaults: %+v, buckets %v", cfg.Costs, cfg.Metrics.Buckets.Cost)
	}
	if s := cfg.Settings(&cfg.Backends[0]); s.Currency != "USD" || s.Prices != nil {
		t.Errorf("a backend without costs: %q %v", s.Currency, s.Prices)
	}
	if !cfg.ClientSettings(&cfg.Clients[0]).SeesCosts {
		t.Error("clients see costs by default")
	}
	cfg = mustParse(t, `
clients:
  - name: laptop
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"]
  - name: shown
    bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000cc"]
    costs: { responses: true }
metrics: { auth: none }
costs: { currency: GBP, responses: false }
backends:
  - name: ollama
    apis: { openai: { base_url: "http://ollama.example.com/v1" } }
    costs:
      currency: EUR
      prices:
        - { model: "Qwen/*", input: 0.05, output: 0.2 }
        - { model: "*", input: 0, output: 0 }
  - name: billed
    apis: { openai: { base_url: "http://billed.example.com/v1" } }
`)
	ollama, billed := cfg.Settings(&cfg.Backends[0]), cfg.Settings(&cfg.Backends[1])
	if ollama.Currency != "EUR" || billed.Currency != "GBP" {
		t.Errorf("currencies: own %q, inherited %q", ollama.Currency, billed.Currency)
	}
	for model, want := range map[string]string{"Qwen/Qwen3-8B": "Qwen/*", "gemma4:e2b": "*"} {
		if p, ok := ollama.PriceFor(model); !ok || p.Model != want {
			t.Errorf("%s: matched %q (%v), want %q", model, p.Model, ok, want)
		}
	}
	if _, ok := billed.PriceFor("anything"); ok {
		t.Error("a backend without prices has no price")
	}
	if cfg.ClientSettings(&cfg.Clients[0]).SeesCosts || !cfg.ClientSettings(&cfg.Clients[1]).SeesCosts {
		t.Error("costs.responses off globally, on for one client")
	}

	priced := func(entries string) string { return minimal + "    costs:\n      prices:\n" + entries }
	for extra, want := range map[string]string{
		minimal + "costs: { currency: euro }\n":                                             `costs.currency: "euro" isn't an ISO 4217 code`,
		minimal + "    costs: { currency: eur }\n":                                          `backends[ollama].costs.currency: "eur" isn't an ISO 4217 code`,
		priced("        - { input: 1 }\n"):                                                  `backends[ollama].costs.prices[0].model: is empty`,
		priced("        - { model: \"[x\", input: 1 }\n"):                                   `prices[0].model: "[x" isn't a valid glob`,
		priced("        - { model: m, cache_read: 1 }\n"):                                   `backends[ollama].costs.prices[0]: set input or output (per million tokens, in USD)`,
		priced("        - { model: m, input: -1 }\n"):                                       `prices[0].input: -1 is negative`,
		priced("        - { model: m, input: .nan }\n"):                                     `prices[0].input: isn't a finite number`,
		priced("        - { model: m, input: 1 }\n        - { model: m, output: 1 }\n"):     `prices[1]: unreachable: prices[0] has the same model "m"`,
		priced("        - { model: \"*\", input: 1 }\n        - { model: m, output: 1 }\n"): `prices[1]: unreachable: "*" at prices[0] matches every model first`,
		strings.Replace(minimal, "metrics:\n", "metrics:\n  buckets: { cost: [] }\n", 1):    `metrics.buckets.cost: needs at least one bucket`,
	} {
		if msg := parseErr(t, extra); !strings.Contains(msg, want) {
			t.Errorf("%q:\n  got  %s\n  want %s", extra, msg, want)
		}
	}
	// The message names the backend's own currency.
	if msg := parseErr(t, minimal+"    costs: { currency: EUR, prices: [{ model: m }] }\n"); !strings.Contains(msg, "in EUR") {
		t.Errorf("currency in the message: %s", msg)
	}
}

func TestURLCredentials(t *testing.T) {
	withURL := func(backend string) string {
		return strings.Replace(minimal, "      openai: { base_url: http://ollama.example.com:11434/v1 }\n", backend, 1)
	}
	msg := parseErr(t, withURL("      openai: { base_url: \"http://svc:s3cret@ollama.example.com/v1\" }\n"))
	if !strings.Contains(msg, "has credentials in it: put them in auth.basic or auth.bearer") || strings.Contains(msg, "s3cret") {
		t.Errorf("credentials in base_url: %s", msg)
	}
	if msg := parseErr(t, withURL("      openai: { base_url: \"http://ollama.example.com/v1\" }\n    tls: { ca_file: /etc/ca.pem }\n")); !strings.Contains(msg, "tls: applies only to https") {
		t.Errorf("tls on http: %s", msg)
	}
	// A proxy may need credentials, so they're allowed there, and hidden wherever the URL is shown.
	raw := withURL("      openai: { base_url: \"https://ollama.example.com/v1\" }\n    proxy_url: \"http://proxyuser:s3cret@proxy.example.com:3128\"\n")
	cfg := mustParse(t, raw)
	lines, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if strings.Contains(l.Value, "s3cret") {
			t.Errorf("check-config shows the proxy password: %s = %s", l.Key, l.Value)
		}
	}
	if msg := parseErr(t, withURL("      openai: { base_url: \"https://ollama.example.com/v1\" }\n    proxy_url: \"ftp://u:s3cret@proxy.example.com\"\n")); strings.Contains(msg, "s3cret") {
		t.Errorf("a validation error shows the proxy password: %s", msg)
	}
}

func TestEmptyClientBackendsFailsClosed(t *testing.T) {
	for _, entry := range []string{"    backends:\n", "    backends: ~\n", "    backends:\n      # - ollama\n"} {
		msg := parseErr(t, strings.Replace(minimal, "  - name: laptop\n", "  - name: laptop\n"+entry, 1))
		if !strings.Contains(msg, "clients[laptop].backends: has no entries, which would allow every backend") {
			t.Errorf("%q: %s", entry, msg)
		}
	}
	// Leaving the key out allows every backend, and the report says so.
	cfg := mustParse(t, minimal)
	lines, _ := Effective(cfg, []byte(minimal))
	for _, l := range lines {
		if l.Key == "clients[laptop].backends" && l.Value != "(every backend)" {
			t.Errorf("report: %q", l.Value)
		}
	}
}
