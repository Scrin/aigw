package backend

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

// Backend is one backend: where it's reached through each API it speaks, and the client that reaches it.
type Backend struct {
	Name     string
	Settings config.BackendSettings
	// Provider overrides gen_ai.provider.name, or is "".
	Provider string
	bases    map[string]*url.URL
	apis     []string
	secrets  Secrets
	client   *http.Client
	obs      observe.Upstream
}

// DefaultHeaders are the client request headers always forwarded to a backend, besides the configured ones.
var DefaultHeaders = []string{"Accept", "User-Agent", "X-Request-Id"}

// New builds a backend's client from its config and secrets.
func New(cfg *config.Config, b *config.Backend, s Secrets, obs observe.Upstream) (*Backend, error) {
	if obs == nil {
		obs = observe.Nop{}
	}
	set := cfg.Settings(b)
	be := &Backend{Name: b.Name, Settings: set, Provider: b.Provider, bases: map[string]*url.URL{}, secrets: s, obs: obs}
	for _, name := range config.KnownAPIs {
		a, ok := b.APIs[name]
		if !ok {
			continue
		}
		u, err := url.Parse(strings.TrimRight(a.BaseURL, "/"))
		if err != nil {
			return nil, fmt.Errorf("backends[%s].apis.%s.base_url: %w", b.Name, name, err)
		}
		be.bases[name] = u
		be.apis = append(be.apis, name)
	}
	var tlsCfg *tls.Config
	if b.TLS != nil {
		var err error
		if tlsCfg, err = tlsConfig(*b.TLS); err != nil {
			return nil, fmt.Errorf("backends[%s].tls: %w", b.Name, err)
		}
	}
	proxy := http.ProxyFromEnvironment
	if b.ProxyURL != "" {
		u, err := url.Parse(b.ProxyURL)
		if err != nil {
			return nil, fmt.Errorf("backends[%s].proxy_url: %w", b.Name, err)
		}
		proxy = http.ProxyURL(u)
	}
	dialer := &net.Dialer{Timeout: set.ConnectTimeout, KeepAlive: 30 * time.Second}
	be.client = &http.Client{
		Transport: &http.Transport{
			Proxy:               proxy,
			DialContext:         dialer.DialContext,
			TLSClientConfig:     tlsCfg,
			TLSHandshakeTimeout: set.ConnectTimeout,
			MaxIdleConns:        0,
			MaxIdleConnsPerHost: set.MaxIdleConns,
			MaxConnsPerHost:     set.MaxConns,
			IdleConnTimeout:     set.IdleConnTimeout,
			ForceAttemptHTTP2:   true,
		},
		// Redirects aren't followed: a backend that redirects is misconfigured, and credentials mustn't follow.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return be, nil
}

// tlsConfig builds a client TLS config.
func tlsConfig(t config.TLS) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: t.ServerName, InsecureSkipVerify: t.InsecureSkipVerify}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading the CA file: %w", err)
		}
		pool, err := certPool(pem)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.CAFile, err)
		}
		cfg.RootCAs = pool
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("reading the client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// Speaks reports whether the backend speaks an API.
func (b *Backend) Speaks(api string) bool { _, ok := b.bases[api]; return ok }

// APIs are the APIs the backend speaks, in aigw's order.
func (b *Backend) APIs() []string { return b.apis }

// URL is the full URL of a path under an API's base URL.
func (b *Backend) URL(api, path string) string { return b.bases[api].String() + path }

// ServerAddress is the host and port the backend is reached at through an API, for server.address and server.port.
func (b *Backend) ServerAddress(api string) (string, int) {
	u, ok := b.bases[api]
	if !ok {
		return "", 0
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = map[string]int{"http": 80, "https": 443}[u.Scheme]
	}
	return u.Hostname(), port
}

// NewRequest builds a request to the backend: the client's forwardable headers, the fixed ones, and the backend's own
// credentials. The client's own credentials never reach a backend.
func (b *Backend) NewRequest(ctx context.Context, method, target string, body []byte, client http.Header) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	for _, h := range append(slices.Clone(DefaultHeaders), b.Settings.ForwardToBackend...) {
		if v := client.Values(h); len(v) > 0 {
			req.Header[http.CanonicalHeaderKey(h)] = slices.Clone(v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range b.secrets.Set {
		req.Header.Set(k, v)
	}
	if b.secrets.Authorization != "" {
		req.Header.Set("Authorization", b.secrets.Authorization)
	}
	return req, nil
}

// Do sends a request, reporting the connection it used and how long a new one took to set up.
func (b *Backend) Do(req *http.Request) (*http.Response, error) {
	var dnsStart, connStart, tlsStart time.Time
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { dnsStart = time.Now() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !dnsStart.IsZero() {
				b.obs.UpstreamConnectPhase(b.Name, "dns", time.Since(dnsStart))
			}
		},
		ConnectStart: func(string, string) {
			if connStart.IsZero() {
				connStart = time.Now()
			}
		},
		ConnectDone: func(_, _ string, err error) {
			if err == nil && !connStart.IsZero() {
				b.obs.UpstreamConnectPhase(b.Name, "connect", time.Since(connStart))
			}
		},
		TLSHandshakeStart: func() { tlsStart = time.Now() },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil && !tlsStart.IsZero() {
				b.obs.UpstreamConnectPhase(b.Name, "tls", time.Since(tlsStart))
			}
		},
		GotConn: func(info httptrace.GotConnInfo) { b.obs.UpstreamConnection(b.Name, info.Reused) },
	}
	return b.client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}

// CloseIdle closes idle connections, at shutdown.
func (b *Backend) CloseIdle() { b.client.CloseIdleConnections() }

// ErrorClass classifies a failed call: connect_error when no connection was made, timeout or cancelled from the
// context, else connection_lost.
func ErrorClass(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)):
		return "timeout"
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		return "cancelled"
	}
	var dnsErr *net.DNSError
	var opErr *net.OpError
	var tlsErr *tls.RecordHeaderError
	var certErr *tls.CertificateVerificationError
	switch {
	case errors.As(err, &dnsErr), errors.As(err, &tlsErr), errors.As(err, &certErr):
		return "connect_error"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "connect_error"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connect_error"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "connection_lost"
}
