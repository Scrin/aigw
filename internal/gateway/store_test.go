package gateway

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Scrin/aigw/internal/testutil"
)

// TestStoreDownRefusesBeforeAuthentication: while the store is down, every API request, with a good credential or a
// bad one, gets 503 in its API's shape with Retry-After, before authentication; nothing reaches a backend. Once the
// store is back, requests are served.
func TestStoreDownRefusesBeforeAuthentication(t *testing.T) {
	var down atomic.Bool
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{storeErr: func() error {
		if down.Load() {
			return errors.New("aigw's store is unavailable: disk full")
		}
		return nil
	}}, map[string]*testutil.Fake{"alpha": fake})
	down.Store(true)
	for _, token := range []string{tokenAgent, "aigw_wrong"} {
		resp := h.post("/v1/chat/completions", token, `{"model":"alpha/m1","messages":[]}`)
		body := readBody(t, resp)
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, `"store_unavailable"`) {
			t.Errorf("with %s: %d, Retry-After %q, %s", token, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
	}
	if v := h.metric("aigw_store_refused_total", map[string]string{"surface": "api"}); v != 2 {
		t.Errorf("refusals counted %v", v)
	}
	if v := h.metric("aigw_auth_attempts_total", nil); v > 0 {
		t.Errorf("credentials were checked while the store was down: %v", v)
	}
	down.Store(false)
	if resp := h.post("/v1/chat/completions", tokenAgent, `{"model":"alpha/m1","messages":[]}`); resp.StatusCode != 200 {
		t.Errorf("with the store back: %d %s", resp.StatusCode, readBody(t, resp))
	}
}
