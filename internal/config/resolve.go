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
	MaxResponseBody            int64
	MaxIdleConns, MaxConns     int
	IdleConnTimeout            time.Duration
	CaptureContent             CaptureMode // "" inherits the global mode
	Provider                   string
	// Currency is the currency of the backend's prices and reported costs; Prices are its price entries, in order.
	Currency string
	Prices   []Price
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
		MaxResponseBody:   int64(c.MaxResponseBody),
		MaxIdleConns:      pickInt(b.Pool.MaxIdleConns, c.Pool.MaxIdleConns),
		MaxConns:          pickInt(b.Pool.MaxConns, c.Pool.MaxConns),
		IdleConnTimeout:   pick(b.Pool.IdleConnTimeout, c.Pool.IdleConnTimeout),
		Provider:          b.Provider,
		Currency:          c.Costs.Currency,
	}
	if b.Costs != nil {
		if b.Costs.Currency != "" {
			s.Currency = b.Costs.Currency
		}
		s.Prices = b.Costs.Prices
	}
	if b.Retries.OnStatus != nil {
		s.RetryOnStatus = b.Retries.OnStatus
	}
	if b.InjectStreamUsage != nil {
		s.InjectStreamUsage = *b.InjectStreamUsage
	}
	if b.MaxResponseBody != nil {
		s.MaxResponseBody = int64(*b.MaxResponseBody)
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
	// Models is the client's model restriction; nil allows every model.
	Models *ModelFilter
	// SeesCosts is whether costs go into this client's responses and prices into its model list.
	SeesCosts bool
	// Spending is what the client may spend; nil is no limit.
	Spending *SpendingLimits
}

// Access is what the client may use: its backends and its models.
func (s ClientSettings) Access() Access { return Access{Backends: s.Backends, Models: s.Models} }

// ClientSettings merges cl's settings over the global ones.
func (c *Config) ClientSettings(cl *Client) ClientSettings {
	s := ClientSettings{
		MaxRequestBody: int64(c.Server.MaxRequestBody), ForwardUsage: c.Streaming.ForwardUsage, Backends: cl.Backends,
		Models: cl.Models, SeesCosts: c.Costs.Responses,
	}
	if cl.Costs != nil && cl.Costs.Responses != nil {
		s.SeesCosts = *cl.Costs.Responses
	}
	if cl.MaxRequestBody != nil {
		s.MaxRequestBody = int64(*cl.MaxRequestBody)
	}
	if cl.Streaming != nil && cl.Streaming.ForwardUsage != "" {
		s.ForwardUsage = cl.Streaming.ForwardUsage
	}
	if cl.CaptureContent != "" {
		s.CaptureContent, _ = ParseCaptureMode(cl.CaptureContent)
	}
	if cl.Limits != nil {
		s.Spending = cl.Limits.Spending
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

// PriceValues are a price entry's prices with the defaults filled in, per million tokens (Request per call).
type PriceValues struct {
	Input, Output, CacheRead, CacheWrite, Reasoning, Request float64
}

// Values fills in a price entry's defaults: cache reads and writes cost what input does, reasoning what output does,
// and there's no per-call fee. An unset input or output price is 0.
func (p Price) Values() PriceValues {
	or := func(v *float64, d float64) float64 {
		if v != nil {
			return *v
		}
		return d
	}
	v := PriceValues{Input: or(p.Input, 0), Output: or(p.Output, 0), Request: or(p.Request, 0)}
	v.CacheRead = or(p.CacheRead, v.Input)
	v.CacheWrite = or(p.CacheWrite, v.Input)
	v.Reasoning = or(p.Reasoning, v.Output)
	return v
}

// PriceFor returns the first of the backend's price entries that matches a model, as the backend knows it.
func (s BackendSettings) PriceFor(model string) (Price, bool) {
	for _, p := range s.Prices {
		if matchAny([]string{p.Model}, model) {
			return p, true
		}
	}
	return Price{}, false
}

// Listed reports whether a backend's discovery filter keeps a model: it matches an include pattern (any model, when
// there are none) and no exclude pattern.
func Listed(include, exclude []string, id string) bool {
	if len(include) > 0 && !matchAny(include, id) {
		return false
	}
	return !matchAny(exclude, id)
}

// Access is what a client may use: the backends (nil for every one) and the models (nil for every one). The zero
// Access allows everything. The router, the model list, the web UI's preview and the settings report all decide
// through it, so there's one answer to whether a client may use a model.
type Access struct {
	Backends []string
	Models   *ModelFilter
}

// AllowsBackend reports whether the client may use a backend.
func (a Access) AllowsBackend(name string) bool {
	return a.Backends == nil || slices.Contains(a.Backends, name)
}

// AllowsModel reports whether the client's model restriction lets a backend's model through, leaving its backends
// aside: resolution tells the two refusals apart.
func (a Access) AllowsModel(backend, model string) bool { return a.Models.Allows(backend, model) }

// Allows reports whether the client may use a backend's model: the backend and the model both.
func (a Access) Allows(backend, model string) bool {
	return a.AllowsBackend(backend) && a.AllowsModel(backend, model)
}

// Allows reports whether a backend's model, as the backend knows it, passes the filter: it matches an include
// pattern (any model, when there are none) and no exclude pattern. A nil filter allows every model.
func (f *ModelFilter) Allows(backend, model string) bool {
	if f == nil {
		return true
	}
	if len(f.Include) > 0 && !slices.ContainsFunc(f.Include, func(p string) bool { return MatchModelPattern(p, backend, model) }) {
		return false
	}
	return !slices.ContainsFunc(f.Exclude, func(p string) bool { return MatchModelPattern(p, backend, model) })
}

// Patterns are the filter's patterns, include then exclude.
func (f *ModelFilter) Patterns() []string {
	if f == nil {
		return nil
	}
	return append(slices.Clone(f.Include), f.Exclude...)
}

// SplitModelPattern splits a client's model pattern on its first '/' into the backend's part and the model's.
func SplitModelPattern(p string) (backend, model string, ok bool) {
	b, m, found := strings.Cut(p, "/")
	return b, m, found && b != "" && m != ""
}

// LiteralBackend reports whether a pattern's backend part names one backend rather than matching several.
func LiteralBackend(part string) bool { return !strings.ContainsAny(part, `*?[\`) }

// MatchModelPattern reports whether a client's model pattern, <backend>/<model>, matches a backend's model: the
// backend part as a glob against the backend's name, the model part as a backend's discovery filter matches.
func MatchModelPattern(p, backend, model string) bool {
	bp, mp, ok := SplitModelPattern(p)
	if !ok {
		return false
	}
	if m, _ := path.Match(bp, backend); !m {
		return false
	}
	return matchAny([]string{mp}, model)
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

// The sources of clients: the config file, or the store (made in the web UI).
const (
	SourceFile  = "file"
	SourceStore = "store"
)

// ClientSet is the clients in force: the config file's and those made in the web UI. It's immutable once built, and
// swapped whole when an admin changes a client, so a request keeps the settings it started with.
type ClientSet struct {
	// Clients are every client in force, the file's first, each once.
	Clients []Client
	// Source is each client's, by name; Disabled marks clients whose credentials are refused.
	Source   map[string]string
	Disabled map[string]bool
	settings map[string]ClientSettings
}

// NewClientSet builds a set from clients, the file's first, with their sources and which are disabled.
func (c *Config) NewClientSet(clients []Client, source map[string]string, disabled map[string]bool) *ClientSet {
	s := &ClientSet{Clients: clients, Source: source, Disabled: disabled, settings: map[string]ClientSettings{}}
	if s.Source == nil {
		s.Source = map[string]string{}
	}
	if s.Disabled == nil {
		s.Disabled = map[string]bool{}
	}
	for i := range clients {
		s.settings[clients[i].Name] = c.ClientSettings(&clients[i])
		if s.Source[clients[i].Name] == "" {
			s.Source[clients[i].Name] = SourceFile
		}
	}
	return s
}

// FileClientSet is the config file's clients alone, as aigw has without store.clients.
func (c *Config) FileClientSet() *ClientSet { return c.NewClientSet(c.Clients, nil, nil) }

// Settings is a client's settings, merged with the global ones.
func (s *ClientSet) Settings(name string) (ClientSettings, bool) {
	cs, ok := s.settings[name]
	return cs, ok
}
