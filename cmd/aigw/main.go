// Command aigw is a self-hosted AI gateway: one OpenAI-compatible API in front of self-hosted backends, routed by
// model prefix, with every request measured and traced.
package main

import (
	"fmt"
	"io"
	"os"
)

const usage = `aigw is a self-hosted AI gateway.

Usage:
  aigw serve [--config FILE]         serve the API
  aigw check-config [--config FILE]  validate the config and print every effective setting
  aigw token                         make a new client token and its config hash
  aigw hash                          hash a password from stdin for basic auth
  aigw version [--notices]           print the version, or the third-party notices

The config file is --config, else $AIGW_CONFIG, else /etc/aigw/aigw.yaml.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "serve":
		err = serve(args[1:], stderr)
	case "check-config":
		err = checkConfig(args[1:], stdout)
	case "token":
		err = token(stdout)
	case "hash":
		err = hash(stdin, stdout, stderr)
	case "version":
		err = printVersion(args[1:], stdout)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "aigw: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "aigw:", err)
		return 1
	}
	return 0
}
