package main

import (
	"flag"
	"fmt"
	"io"
	"runtime"

	"github.com/Scrin/aigw/internal/notices"
	"github.com/Scrin/aigw/internal/version"
)

func printVersion(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stdout)
	showNotices := fs.Bool("notices", false, "print the third-party notices")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showNotices {
		_, err := io.WriteString(stdout, notices.Text)
		return err
	}
	_, err := fmt.Fprintf(stdout, "aigw %s %s %s/%s\n", version.String(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return err
}
