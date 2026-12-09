//go:build embed

package webui

import (
	"embed"
	"io/fs"
)

// dist is Vite's build of web/. Building with -tags embed needs it: run `npm run build` in web/ first.
//
//go:embed all:dist
var dist embed.FS

// notices are the web UI's third-party notices, which web/scripts/notices.mjs writes and `npm run check` keeps
// current.
//
//go:embed third-party-notices.txt
var notices string

// Files returns the web UI built into this binary.
func Files() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is a valid, embedded directory
	}
	return sub
}

// Notices returns the third-party notices of the web UI's packages, which this binary carries.
func Notices() string { return notices }
