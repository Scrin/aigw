//go:build !embed

package webui

import "io/fs"

// Files returns nil: this binary was built without -tags embed, so it has no web UI.
func Files() fs.FS { return nil }

// Notices returns "": a binary without the web UI carries none of its packages.
func Notices() string { return "" }
