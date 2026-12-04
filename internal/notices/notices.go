// Package notices carries the third-party notices the binary and image ship with: Go itself and every Go module built
// in, with their licences. `go run ./internal/tools/notices` writes the file; a test keeps it current.
package notices

import _ "embed"

// Text is the third-party notices.
//
//go:embed third-party-notices.txt
var Text string
