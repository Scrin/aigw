package webapi

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/config"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func TestSettings(t *testing.T) {
	f := newFixture(t, aliceConfig())
	raw := []byte(testUIConfig + aliceConfig())
	settings, err := config.Effective(f.api.cfg, raw)
	if err != nil {
		t.Fatal(err)
	}
	f.api.o.Settings = settings
	if code, _, _ := f.do("GET", "/ui/api/settings", "", nil); code != 401 {
		t.Errorf("settings without a session: %d", code)
	}
	_, c := f.login()
	code, _, body := f.do("GET", "/ui/api/settings", "", nil, c)
	if code != 200 || !strings.Contains(body, `{"key":"ui.enabled","value":"true","source":"config"}`) {
		t.Fatalf("settings: %d %.300s", code, body)
	}
	if strings.Contains(body, "$argon2id$v=19$m=") {
		t.Error("the settings show a password hash")
	}
	// The golden file the web UI's tests read: the report for a small config, the hash masked as it always is.
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, []byte(body), "", "  ")
	path := filepath.Join("testdata", "settings.json")
	if *update {
		_ = os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil { //nolint:gosec // test data for anyone to read
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(want, pretty.Bytes()) {
		t.Errorf("testdata/settings.json changed (%v): run go test ./internal/webapi -update, and update the web UI to match", err)
	}
}
