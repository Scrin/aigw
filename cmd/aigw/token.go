package main

import (
	"fmt"
	"io"

	"github.com/Scrin/aigw/internal/auth"
)

// token prints a new random token, which the client sends, and its hash, which goes in the config.
func token(stdout io.Writer) error {
	tok, h, err := auth.NewToken()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "token (give this to the client; it isn't stored anywhere):\n  %s\n\nconfig (the client's or metrics' bearer_token_hashes):\n  - %q\n", tok, h)
	return err
}
