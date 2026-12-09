//go:build embed

package webui_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/webui"
)

// TestEmbedded checks that a build with -tags embed carries the web UI Vite built, and its packages' notices.
func TestEmbedded(t *testing.T) {
	files := webui.Files()
	if files == nil {
		t.Fatal("no web UI in a build with -tags embed")
	}
	h, err := webui.NewHandler(files, "/ui")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/requests/r1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<div id="root">`) || !strings.Contains(rec.Body.String(), `<base href="/ui/">`) {
		t.Errorf("GET /requests/r1: %d %q, want the built index.html with its base", rec.Code, rec.Body)
	}
	if !strings.Contains(webui.Notices(), "## The web UI's packages") {
		t.Error("the build carries no web UI notices")
	}
}
