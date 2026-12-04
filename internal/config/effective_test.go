package config

import (
	"strings"
	"testing"
)

func TestEffective(t *testing.T) {
	raw := minimal + "server: { listen: ':9000' }\n"
	cfg := mustParse(t, raw)
	lines, err := Effective(cfg, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, l := range lines {
		got[l.Key] = l
	}
	check := func(key, value, source string) {
		t.Helper()
		l, ok := got[key]
		if !ok {
			t.Errorf("%s missing", key)
			return
		}
		if l.Value != value || l.Source != source {
			t.Errorf("%s = %q (%s), want %q (%s)", key, l.Value, l.Source, value, source)
		}
	}
	check("server.listen", `:9000`, FromConfig)
	check("server.shutdown_grace", "30s", FromDefault)
	check("backends[ollama].effective.timeouts.request", "10m0s", "inherited from timeouts.request")
	check("clients[laptop].effective.max_request_body", "32MiB", "inherited from server.max_request_body")
	l := got["clients[laptop].bearer_token_hashes"]
	if strings.Contains(l.Value, "0000000000aa") || l.Source != FromConfig {
		t.Errorf("hash not masked or wrong source: %+v", l)
	}
	if v := got["metrics.auth"].Value; v == "" || strings.Contains(v, "0000000000bb") {
		t.Errorf("metrics.auth missing or unmasked: %q", v)
	}
}
