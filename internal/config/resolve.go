package config

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// BackendSettings are one backend's settings with the global defaults merged in.
type BackendSettings struct {
	ConnectTimeout, RequestTimeout, StreamIdleTimeout time.Duration

	RetryMax                   int
	RetryInitial, RetryMaxWait time.Duration
	RetryOnStatus              []int

	DiscoveryEnabled           bool
	DiscoveryInterval, Timeout time.Duration
	Include, Exclude, Models   []string
	ForwardUnknown             bool
	ForwardToBackend, ToClient []string
	InjectStreamUsage          bool
	MaxIdleConns, MaxConns     int
	IdleConnTimeout            time.Duration
	CaptureContent             CaptureMode // "" inherits the global mode
	Provider                   string
}

// Settings merges b's settings over the global ones.
func (c *Config) Settings(b *Backend) BackendSettings {
	pick := func(own, global *Duration) time.Duration {
		if own != nil {
			return own.D()
		}
		return global.D()
	}
	pickInt := func(own, global *int) int {
		if own != nil {
			return *own
		}
		return *global
	}
	s := BackendSettings{
		ConnectTimeout:    pick(b.Timeouts.Connect, c.Timeouts.Connect),
		RequestTimeout:    pick(b.Timeouts.Request, c.Timeouts.Request),
		StreamIdleTimeout: pick(b.Timeouts.StreamIdle, c.Timeouts.StreamIdle),
		RetryMax:          pickInt(b.Retries.Max, c.Retries.Max),
		RetryInitial:      pick(b.Retries.InitialBackoff, c.Retries.InitialBackoff),
		RetryMaxWait:      pick(b.Retries.MaxBackoff, c.Retries.MaxBackoff),
		RetryOnStatus:     c.Retries.OnStatus,
		DiscoveryEnabled:  b.Discovery.Enabled == nil || *b.Discovery.Enabled,
		DiscoveryInterval: pick(b.Discovery.Interval, c.Discovery.Interval),
		Timeout:           pick(b.Discovery.Timeout, c.Discovery.Timeout),
		Include:           b.Discovery.Include,
		Exclude:           b.Discovery.Exclude,
		Models:            b.Discovery.Models,
		ForwardUnknown:    b.Discovery.UnknownModels == UnknownForward,
		ForwardToBackend:  mergeHeaders(c.Headers.ForwardToBackend, b.Headers.ForwardToBackend),
		ToClient:          mergeHeaders(c.Headers.ForwardToClient, b.Headers.ForwardToClient),
		InjectStreamUsage: c.InjectStreamUsage,
		MaxIdleConns:      pickInt(b.Pool.MaxIdleConns, c.Pool.MaxIdleConns),
		MaxConns:          pickInt(b.Pool.MaxConns, c.Pool.MaxConns),
		IdleConnTimeout:   pick(b.Pool.IdleConnTimeout, c.Pool.IdleConnTimeout),
		Provider:          b.Provider,
	}
	if b.Retries.OnStatus != nil {
		s.RetryOnStatus = b.Retries.OnStatus
	}
	if b.InjectStreamUsage != nil {
		s.InjectStreamUsage = *b.InjectStreamUsage
	}
	if b.CaptureContent != "" {
		s.CaptureContent, _ = ParseCaptureMode(b.CaptureContent)
	}
	return s
}

// mergeHeaders returns the global list with a backend's additions, canonical and without repeats.
func mergeHeaders(global, own []string) []string {
	var out []string
	for _, h := range append(slices.Clone(global), own...) {
		ch := http.CanonicalHeaderKey(h)
		if !slices.Contains(out, ch) {
			out = append(out, ch)
		}
	}
	return out
}

// ClientSettings are one client's settings with the global defaults merged in.
type ClientSettings struct {
	MaxRequestBody int64
	ForwardUsage   string
	CaptureContent CaptureMode // "" inherits
	// Backends is nil when the client may use every backend.
	Backends []string
}

// ClientSettings merges cl's settings over the global ones.
func (c *Config) ClientSettings(cl *Client) ClientSettings {
	s := ClientSettings{MaxRequestBody: int64(c.Server.MaxRequestBody), ForwardUsage: c.Streaming.ForwardUsage, Backends: cl.Backends}
	if cl.MaxRequestBody != nil {
		s.MaxRequestBody = int64(*cl.MaxRequestBody)
	}
	if cl.Streaming != nil && cl.Streaming.ForwardUsage != "" {
		s.ForwardUsage = cl.Streaming.ForwardUsage
	}
	if cl.CaptureContent != "" {
		s.CaptureContent, _ = ParseCaptureMode(cl.CaptureContent)
	}
	return s
}

// MaxRequestBody is the largest body any client may send, which bounds what the server reads before it knows the client.
func (c *Config) MaxRequestBody() int64 {
	m := int64(c.Server.MaxRequestBody)
	for i := range c.Clients {
		if b := c.Clients[i].MaxRequestBody; b != nil {
			m = max(m, int64(*b))
		}
	}
	return m
}

// Env reads environment variables and files: the process's own in production, fakes in tests.
type Env struct {
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
}

// OSEnv is the process's environment and file system.
func OSEnv() Env { return Env{Getenv: os.Getenv, ReadFile: os.ReadFile} }

// Secret reads a value from a file or an environment variable, whichever is named. A file's trailing line break is
// dropped, as secrets written by editors and orchestrators end in one.
func (e Env) Secret(file, env string) (string, error) {
	switch {
	case file != "":
		b, err := e.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", file, err)
		}
		v := strings.TrimRight(string(b), "\r\n")
		if v == "" {
			return "", fmt.Errorf("%s is empty", file)
		}
		return v, nil
	case env != "":
		v := e.Getenv(env)
		if v == "" {
			return "", fmt.Errorf("the environment variable %s is unset or empty", env)
		}
		return v, nil
	}
	return "", nil
}

// Listed reports whether a backend's discovery filter keeps a model: it matches an include pattern (any model, when
// there are none) and no exclude pattern.
func Listed(include, exclude []string, id string) bool {
	if len(include) > 0 && !matchAny(include, id) {
		return false
	}
	return !matchAny(exclude, id)
}

func matchAny(patterns []string, id string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, id); ok {
			return true
		}
		// A model ID can hold '/', which path.Match won't cross with '*'; match the pattern against the whole ID too.
		if strings.Contains(id, "/") && strings.HasSuffix(p, "*") && strings.HasPrefix(id, strings.TrimSuffix(p, "*")) {
			return true
		}
	}
	return false
}
