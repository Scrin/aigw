package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/sse"
	"github.com/Scrin/aigw/internal/testutil"
)

// uiUser is a UI user, carol, with password pw-carol and token aigw_ui_carol.
func uiUser(t *testing.T) string {
	t.Helper()
	pw, err := auth.HashPassword("pw-carol")
	if err != nil {
		t.Fatal(err)
	}
	return `{ name: carol, basic: { username: carol, password_hash: "` + pw + `" }, bearer_token_hashes: ["` + auth.HashToken("aigw_ui_carol") + `"] }`
}

func uiLogin(t *testing.T, base string, headers map[string]string) []*http.Cookie {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/api/login", strings.NewReader(`{"username":"carol","password":"pw-carol"}`))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Cookies()
}

func TestSettingUIPathBasePathAndSecureCookie(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	a, _, stop := startServerWith(t, settingsConfig(fake, `
server: { listen: "127.0.0.1:0", base_path: /gw, trusted_proxies: [127.0.0.1] }
ui: { enabled: true, path: /dash, auth: { users: [`+uiUser(t)+`] } }
`, ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	base := "http://" + a.API + "/gw/dash"
	if code, _, body := get(t, base+"/requests", ""); code != 200 || !strings.Contains(body, `<base href="/gw/dash/">`) {
		t.Errorf("the UI at /gw/dash: %d %s", code, body)
	}
	if code, h, body := get(t, base+"/assets/app-1a2b.js", ""); code != 200 || body != "console.log('aigw')" || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Errorf("an asset under /gw/dash: %d %q %v", code, body, h)
	}
	if code, _, _ := get(t, base+"/assets/gone.js", ""); code != 404 {
		t.Errorf("a missing asset: %d", code)
	}
	if code, _, _ := get(t, "http://"+a.API+"/ui/", ""); code != 404 {
		t.Errorf("the default path still answers: %d", code)
	}
	// auto: Secure behind a trusted proxy that says the client used HTTPS, not otherwise.
	cookies := uiLogin(t, base, map[string]string{"X-Forwarded-Proto": "https"})
	if len(cookies) != 1 || cookies[0].Name != "__Secure-aigw_ui_session" || !cookies[0].Secure || cookies[0].Path != "/gw/dash/" {
		t.Errorf("over HTTPS: %+v", cookies)
	}
	cookies = uiLogin(t, base, nil)
	if len(cookies) != 1 || cookies[0].Name != "aigw_ui_session" || cookies[0].Secure {
		t.Errorf("over plain HTTP: %+v", cookies)
	}
}

func TestSettingUIListenAndTracing(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	a, logs, stop := startServerWith(t, settingsConfig(fake, `
ui: { enabled: true, listen: "127.0.0.1:0", auth: { users: [`+uiUser(t)+`] } }
telemetry: { traces: { ui: true } }
`, ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	if a.UI == "" || a.UI == a.API {
		t.Fatalf("no listener of the UI's own: %+v", a)
	}
	if code, _, _ := get(t, "http://"+a.API+"/ui/", ""); code != 404 {
		t.Errorf("the UI on the API listener: %d", code)
	}
	ui := "http://" + a.UI + "/ui"
	code, h, _ := get(t, ui+"/api/session", "Bearer aigw_ui_carol")
	if code != 200 || len(h.Get("X-Trace-Id")) != 32 {
		t.Errorf("a traced UI request: %d %v", code, h)
	}
	if _, h, _ := get(t, ui+"/", ""); h.Get("X-Trace-Id") != "" {
		t.Error("the UI's files are traced")
	}
	if !strings.Contains(logs.String(), `"msg":"web ui"`) || !strings.Contains(logs.String(), `"ui_address":"`+a.UI+`"`) {
		t.Error("no startup line for the web UI")
	}
	// The settings, as check-config prints them: the file's, and telemetry's as the resolver worked them out.
	code, _, body := get(t, ui+"/api/settings", "Bearer aigw_ui_carol")
	if code != 200 || !strings.Contains(body, `{"key":"ui.listen","value":"127.0.0.1:0","source":"config"}`) ||
		!strings.Contains(body, `{"key":"telemetry.traces.ui","value":"true","source":"config"}`) || strings.Contains(body, "$argon2id$v=") {
		t.Errorf("settings: %d %.400s", code, body)
	}
}

func TestSettingUIUntracedByDefault(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	a, _, stop := startServerWith(t, settingsConfig(fake, `ui: { enabled: true, auth: { users: [`+uiUser(t)+`] } }`+"\n", ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	if code, h, _ := get(t, "http://"+a.API+"/ui/api/session", "Bearer aigw_ui_carol"); code != 200 || h.Get("X-Trace-Id") != "" {
		t.Errorf("a UI request is traced with telemetry.traces.ui off: %d %v", code, h)
	}
}

func TestSettingUIAuthNoneIsARelaxation(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	a, logs, stop := startServerWith(t, settingsConfig(fake, "ui: { enabled: true, auth: none }\n", ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	if _, _, m := get(t, "http://"+a.API+"/metrics", ""); !strings.Contains(m, `aigw_config_relaxed_security{aigw_backend="",setting="ui_auth_none"} 1`) {
		t.Error("an open UI isn't a relaxation")
	}
	if !strings.Contains(logs.String(), `"setting":"ui_auth_none"`) {
		t.Error("no startup warning")
	}
	if code, _, body := get(t, "http://"+a.API+"/ui/api/session", ""); code != 200 || !strings.Contains(body, `"via":"none"`) {
		t.Errorf("the open UI: %d %s", code, body)
	}
}

func TestSettingUIInsecureCookieIsARelaxation(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	a, logs, stop := startServerWith(t, settingsConfig(fake, `ui: { enabled: true, auth: { users: [`+uiUser(t)+`], session: { secure_cookie: never } } }`+"\n", ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	if _, _, m := get(t, "http://"+a.API+"/metrics", ""); !strings.Contains(m, `aigw_config_relaxed_security{aigw_backend="",setting="ui_insecure_cookie"} 1`) {
		t.Error("a cookie that's never Secure isn't a relaxation")
	}
	if !strings.Contains(logs.String(), `"setting":"ui_insecure_cookie"`) {
		t.Error("no startup warning")
	}
}

// TestUIStreamFollowsACall is the live view end to end: a script follows the stream while a streamed chat call runs,
// and sees it start, stream and end with its usage.
func TestUIStreamFollowsACall(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	fake.SetWords("one", "two", "three")
	fake.Script(testutil.Step{StallAfter: 2, StallFor: 300 * time.Millisecond})
	a, _, stop := startServerWith(t, settingsConfig(fake, `ui: { enabled: true, auth: { users: [`+uiUser(t)+`] } }`+"\n", ""), hooks{uiFiles: testUI})
	defer func() { _ = stop() }()
	base := "http://" + a.API
	waitReady(t, base, "/readyz")
	req, _ := http.NewRequest("GET", base+"/ui/api/stream", nil)
	req.Header.Set("Authorization", "Bearer aigw_ui_carol")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := make(chan sse.Event, 256)
	go func() {
		r := sse.NewReader(resp.Body)
		for {
			ev, err := r.Next()
			if err != nil {
				close(events)
				return
			}
			events <- ev
		}
	}()
	if ev := <-events; ev.Name != "snapshot" {
		t.Fatalf("first event: %s", ev.Name)
	}
	go func() {
		req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer aigw_client")
		req.Header.Set("Content-Type", "application/json")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	var phases []string
	deadline := time.After(10 * time.Second)
	for {
		var ev sse.Event
		select {
		case ev = <-events:
		case <-deadline:
			t.Fatalf("the call never ended; phases seen: %v", phases)
		}
		if ev.Name != "requests" {
			continue
		}
		var r live.RequestsEvent
		if err := json.Unmarshal(ev.Data, &r); err != nil {
			t.Fatal(err)
		}
		for _, v := range r.Upsert {
			phases = append(phases, v.Phase)
		}
		for _, p := range r.Progress {
			phases = append(phases, "progress:"+strconv.FormatInt(p.Chunks, 10))
		}
		if len(r.Ended) == 0 {
			continue
		}
		v := r.Ended[0]
		if v.Phase != "done" || v.Outcome != "ok" || v.Model != "fake/m1" || v.Client != "c" || !v.Stream || v.Usage == nil || v.Usage.Output != 3 || v.Chunks < 3 {
			t.Errorf("the ended call: %+v", v)
		}
		if !slices.Contains(phases, "streaming") {
			t.Errorf("never seen streaming: %v", phases)
		}
		return
	}
}
