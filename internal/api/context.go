package api

import (
	"context"
	"errors"
)

// ErrShutdown is the cause of a request's context being cancelled because the shutdown grace ran out, so the gateway
// can tell it from a client going away.
var ErrShutdown = errors.New("aigw is shutting down")

type ctxKey int

const (
	clientAddressKey ctxKey = iota
)

// WithClientAddress returns ctx carrying the client's address: the socket's, or X-Forwarded-For's from a trusted proxy.
func WithClientAddress(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, clientAddressKey, addr)
}

// ClientAddress returns the client's address, or "".
func ClientAddress(ctx context.Context) string {
	s, _ := ctx.Value(clientAddressKey).(string)
	return s
}
