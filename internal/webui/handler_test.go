package webui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Scrin/aigw/internal/webui"
)

func TestHandler(t *testing.T) {
	h, err := webui.NewHandler(fstest.MapFS{
		"index.html":           {Data: []byte(`<!doctype html><html lang="en"><head><title>index</title></head></html>`)},
		"favicon.svg":          {Data: []byte("<svg/>")},
		"assets/index-abc1.js": {Data: []byte("console.log(1)")},
	}, "/aigw/ui")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, want, cache, contentType string
		code                           int
	}{
		{"/", `<head><base href="/aigw/ui/"><title>index`, "no-cache", "text/html", 200},
		{"", `<base href="/aigw/ui/">`, "no-cache", "text/html", 200},
		{"/requests/r812", `<base href="/aigw/ui/">`, "no-cache", "text/html", 200},
		{"/index.html", `<base href="/aigw/ui/">`, "no-cache", "text/html", 200},
		{"/assets", "index", "no-cache", "text/html", 200},
		{"/assets/index-abc1.js", "console.log", "public, max-age=31536000, immutable", "javascript", 200},
		{"/favicon.svg", "<svg", "no-cache", "image/svg+xml", 200},
		{"/../index.html", `<base href="/aigw/ui/">`, "no-cache", "text/html", 200},
		{"/assets/gone-9f8e.js", "", "", "", 404},
		{"/robots.txt", "", "", "", 404},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = tc.path
		h.ServeHTTP(rec, req)
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.path, rec.Code, tc.code)
			continue
		}
		hd := rec.Header()
		if !strings.Contains(hd.Get("Content-Security-Policy"), "base-uri 'self'") || hd.Get("X-Content-Type-Options") != "nosniff" ||
			hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: security headers %v", tc.path, hd)
		}
		if tc.code != 200 {
			continue
		}
		if !strings.Contains(string(body), tc.want) || hd.Get("Cache-Control") != tc.cache || !strings.Contains(hd.Get("Content-Type"), tc.contentType) {
			t.Errorf("%s: %q, Cache-Control %q, Content-Type %q; want %q, %q, %q", tc.path, body, hd.Get("Cache-Control"),
				hd.Get("Content-Type"), tc.want, tc.cache, tc.contentType)
		}
	}
}

func TestHandlerEscapesTheMount(t *testing.T) {
	h, err := webui.NewHandler(fstest.MapFS{"index.html": {Data: []byte("<head></head>")}}, `/a"b`)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `<base href="/a&#34;b/">`) {
		t.Errorf("the mount isn't escaped: %s", rec.Body)
	}
}

func TestHandlerRefusesABrokenBuild(t *testing.T) {
	if _, err := webui.NewHandler(fstest.MapFS{}, "/ui"); err == nil || !strings.Contains(err.Error(), "npm run build") {
		t.Errorf("a build without index.html: %v, want an error that says how to fix it", err)
	}
	if _, err := webui.NewHandler(fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, "/ui"); err == nil {
		t.Error("an index.html without <head> was accepted")
	}
}
