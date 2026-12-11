package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/testutil"
)

// uiAs sends a request to the UI's API with a UI user's token, as an admin's script would.
func uiAs(t *testing.T, base, token, method, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+"/ui/api"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func chatAs(t *testing.T, base, authz string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","messages":[]}`))
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestClientsFromTheUI: an admin makes a client and its token works at once; disabling it and revoking its
// credentials apply from the next request, a cached password included; a viewer changes nothing; after a restart the
// store's client still works.
func TestClientsFromTheUI(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	pw, _ := auth.HashPassword("pw")
	conf := settingsConfig(fake, `
ui:
  enabled: true
  auth:
    users:
      - { name: ada, basic: { username: ada, password_hash: "`+pw+`" }, bearer_token_hashes: ["`+auth.HashToken("aigw_ui_ada")+`"], role: admin }
      - { name: vera, basic: { username: vera, password_hash: "`+pw+`" }, bearer_token_hashes: ["`+auth.HashToken("aigw_ui_vera")+`"] }
store:
  driver: sqlite
  sqlite: { path: `+filepath.Join(t.TempDir(), "aigw.db")+` }
  clients: { enabled: true }
`, "")
	a, logs, stop := startServerWith(t, conf, hooks{uiFiles: testUI})
	base := "http://" + a.API
	waitReady(t, base, "/readyz")
	if c := chatAs(t, base, "Bearer aigw_ci"); c != 401 {
		t.Fatalf("an unknown token: %d", c)
	}
	code, body := uiAs(t, base, "aigw_ui_ada", "POST", "/clients", `{"name":"ci","backends":["fake"],"token":{"token":"aigw_ci"}}`)
	if code != 201 {
		t.Fatalf("create: %d %s\n%s", code, body, logs)
	}
	if c := chatAs(t, base, "Bearer aigw_ci"); c != 200 {
		t.Errorf("the new client's token: %d", c)
	}
	if code, _ := uiAs(t, base, "aigw_ui_vera", "PATCH", "/clients/ci", `{"revision":1,"enabled":false}`); code != 403 {
		t.Errorf("a viewer's change: %d", code)
	}
	if code, _ := uiAs(t, base, "aigw_ui_ada", "PATCH", "/clients/ci", `{"revision":1,"enabled":false}`); code != 200 {
		t.Fatalf("disable: %d", code)
	}
	if c := chatAs(t, base, "Bearer aigw_ci"); c != 401 {
		t.Errorf("a disabled client's token: %d", c)
	}
	_, _ = uiAs(t, base, "aigw_ui_ada", "PATCH", "/clients/ci", `{"revision":2,"enabled":true}`)
	if code, body := uiAs(t, base, "aigw_ui_ada", "PUT", "/clients/ci/basic", `{"username":"ci","password":"pw-ci"}`); code != 200 {
		t.Fatalf("basic: %d %s", code, body)
	}
	ciBasic := basic("ci", "pw-ci")
	if c := chatAs(t, base, ciBasic); c != 200 {
		t.Errorf("the new password: %d", c)
	}
	if c := chatAs(t, base, ciBasic); c != 200 { // now cached
		t.Errorf("the password again: %d", c)
	}
	if code, _ := uiAs(t, base, "aigw_ui_ada", "DELETE", "/clients/ci/basic", `{}`); code != 200 {
		t.Fatalf("remove basic: %d", code)
	}
	if c := chatAs(t, base, ciBasic); c != 401 {
		t.Errorf("a removed password, cached a moment ago: %d", c)
	}
	_, list := uiAs(t, base, "aigw_ui_ada", "GET", "/clients", "")
	var got struct {
		Clients []clientListed `json:"clients"`
	}
	_ = json.Unmarshal([]byte(list), &got)
	if len(got.Clients) != 2 || got.Clients[1].Name != "ci" || got.Clients[1].Source != "store" {
		t.Errorf("the list: %s", list)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	a, _, stop = startServerWith(t, conf, hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	base = "http://" + a.API
	waitReady(t, base, "/readyz")
	if c := chatAs(t, base, "Bearer aigw_ci"); c != 200 {
		t.Errorf("the store's client after a restart: %d", c)
	}
}

type clientListed struct {
	Name, Source string
}
