// Package webui serves the web UI: the static files Vite builds from web/ into dist/, embedded in the binary when it's
// built with -tags embed. Without the tag, Files returns nil and the binary has no UI.
package webui

import (
	"bytes"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// CSP allows the UI only its own files and API. Vite's build has no inline scripts, and Tailwind's output is a
// stylesheet file, so nothing needs an exception; base-uri allows the <base> the handler writes into index.html.
const CSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'self'; form-action 'none'"

// SecurityHeaders sets the headers every UI response carries.
func SecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", CSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// NewHandler serves the built UI in fsys, mounted at mount (such as /ui, or /aigw/ui under a base path), to requests
// whose paths are relative to the mount, as http.StripPrefix leaves them. Files are served as they are: hashed assets
// cached for a year, the rest revalidated. A missing path with a file extension is a 404; any other path gets
// index.html, so the UI's own router decides what it shows. index.html gets <base href="{mount}/">, so a deep link
// still finds the assets, which Vite's relative base names relative to the page.
func NewHandler(fsys fs.FS, mount string) (http.Handler, error) {
	index, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil, errors.New("this build's web UI has no index.html; rebuild it with `npm run build` in web/")
	}
	i := bytes.Index(index, []byte("<head>"))
	if i < 0 {
		return nil, errors.New("the web UI's index.html has no <head> to put the base address in; rebuild it with `npm run build` in web/")
	}
	i += len("<head>")
	base := `<base href="` + html.EscapeString(mount+"/") + `">`
	page := append(append(append([]byte{}, index[:i]...), base...), index[i:]...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SecurityHeaders(w.Header())
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "" && name != "index.html" {
			// fs.FS takes only unrooted paths without "..", and path.Clean of a rooted path has removed them, so name
			// can't leave fsys.
			if fi, err := fs.Stat(fsys, name); err == nil && !fi.IsDir() {
				cache := "no-cache"
				if strings.HasPrefix(name, "assets/") {
					cache = "public, max-age=31536000, immutable"
				}
				w.Header().Set("Cache-Control", cache)
				http.ServeFileFS(w, r, fsys, name) //nolint:gosec // name can't leave fsys, see above
				return
			}
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(page)
	}), nil
}
