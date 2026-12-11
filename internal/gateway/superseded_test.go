package gateway

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/testutil"
)

// TestClientGoneWhileChecked: auth's table and the client set are put in force one after the other, so a request
// can pass auth with a client the set no longer has, or has disabled. It's refused as auth would refuse it now (401,
// counted), never served with settings its client no longer has: no settings would mean every backend.
func TestClientGoneWhileChecked(t *testing.T) {
	var state atomic.Value // "", "deleted" or "disabled"
	state.Store("")
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{clientSet: func(cfg *config.Config) *config.ClientSet {
		var cl []config.Client
		disabled := map[string]bool{}
		for _, c := range cfg.Clients {
			switch {
			case c.Name != "agent":
			case state.Load() == "deleted":
				continue
			case state.Load() == "disabled":
				disabled[c.Name] = true
			}
			cl = append(cl, c)
		}
		return cfg.NewClientSet(cl, nil, disabled)
	}}, map[string]*testutil.Fake{"alpha": fake})
	for i, s := range []string{"deleted", "disabled"} {
		state.Store(s)
		for _, path := range []string{"/v1/chat/completions", "/v1/models"} {
			resp := h.do("GET", path, tokenAgent, "", nil)
			if path == "/v1/chat/completions" {
				resp = h.post(path, tokenAgent, `{"model":"alpha/m1","messages":[]}`)
			}
			body := readBody(t, resp)
			if resp.StatusCode != 401 || !strings.Contains(body, "invalid_api_key") {
				t.Errorf("%s client, %s: %d %s", s, path, resp.StatusCode, body)
			}
		}
		if v := h.metric("aigw_auth_superseded_total", nil); v != float64(2*(i+1)) {
			t.Errorf("%s: refusals counted %v", s, v)
		}
	}
	state.Store("")
	if resp := h.post("/v1/chat/completions", tokenAgent, `{"model":"alpha/m1","messages":[]}`); resp.StatusCode != 200 {
		t.Errorf("in force again: %d %s", resp.StatusCode, readBody(t, resp))
	}
	if resp := h.post("/v1/chat/completions", tokenRestricted, `{"model":"alpha/m1","messages":[]}`); resp.StatusCode != 200 {
		t.Errorf("another client: %d %s", resp.StatusCode, readBody(t, resp))
	}
}
