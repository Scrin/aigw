package main

import (
	"flag"
	"fmt"
	"io"
	"runtime"

	"github.com/Scrin/aigw/internal/notices"
	"github.com/Scrin/aigw/internal/version"
	"github.com/Scrin/aigw/internal/webui"
)

func printVersion(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stdout)
	showNotices := fs.Bool("notices", false, "print the third-party notices")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showNotices {
		// The web UI's packages follow Go's, in a build that carries the UI.
		_, err := io.WriteString(stdout, notices.Text+webui.Notices())
		return err
	}
	_, err := fmt.Fprintf(stdout, "aigw %s %s %s/%s\n", version.String(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return err
}
