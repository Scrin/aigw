package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Scrin/aigw/internal/logging"
)

// KnownAPIs are the APIs a backend can speak. The MVP has one.
var KnownAPIs = []string{"openai"}

// ProtectedHeaders can never be configured to pass between client and backend, nor set on a backend's requests:
// credentials, cookies, framing and hop-by-hop headers, and the trace headers aigw manages itself.
var ProtectedHeaders = []string{
	"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "Host", "Content-Length", "Transfer-Encoding",
	"Connection", "Keep-Alive", "Te", "Trailer", "Upgrade", "Proxy-Connection", "Proxy-Authenticate",
	"Www-Authenticate", "Traceparent", "Tracestate", "Baggage", "Traceresponse", "X-Trace-Id", "X-Api-Key",
}

var (
	backendNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	clientNameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	tokenHashRE   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	headerNameRE  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	currencyRE    = regexp.MustCompile(`^[A-Z]{3}$`)
)

// errs collects validation errors, each naming the key it's about.
type errs []error

func (e *errs) add(key, format string, args ...any) {
	*e = append(*e, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

// Validate checks the whole configuration and returns every problem it finds at once.
func (c *Config) Validate() error {
	var e errs
	c.validateServer(&e)
	c.validateAuth(&e)
	validateHeaderList(&e, "headers.forward_to_backend", c.Headers.ForwardToBackend)
	validateHeaderList(&e, "headers.forward_to_client", c.Headers.ForwardToClient)
	validateTimeouts(&e, "timeouts", c.Timeouts, true)
	validateRetries(&e, "retries", c.Retries, true)
	validatePositive(&e, "discovery.interval", c.Discovery.Interval, true)
	validatePositive(&e, "discovery.timeout", c.Discovery.Timeout, true)
	validatePool(&e, "pool", c.Pool, true)
	if c.MaxResponseBody <= 0 {
		e.add("max_response_body", "must be more than 0")
	}
	if c.Routing.DefaultBackend != "" && c.backend(c.Routing.DefaultBackend) == nil {
		e.add("routing.default_backend", "no backend is named %q", c.Routing.DefaultBackend)
	}
	validateForwardUsage(&e, "streaming.forward_usage", c.Streaming.ForwardUsage, false)
	c.validateClients(&e)
	c.validateMetrics(&e)
	c.validateUI(&e)
	c.validateBackends(&e)
	c.validateAliases(&e)
	validateCurrency(&e, "costs.currency", c.Costs.Currency, true)
	c.validateLimits(&e)
	c.validateStore(&e)
	c.validateTelemetry(&e)
	c.validateLogging(&e)
	return errors.Join(e...)
}

func (c *Config) backend(name string) *Backend {
	for i := range c.Backends {
		if c.Backends[i].Name == name {
			return &c.Backends[i]
		}
	}
	return nil
}

func (c *Config) client(name string) *Client {
	for i := range c.Clients {
		if c.Clients[i].Name == name {
			return &c.Clients[i]
		}
	}
	return nil
}

func (c *Config) validateServer(e *errs) {
	s := c.Server
	validateListen(e, "server.listen", s.Listen)
	if s.BasePath != "" && (!strings.HasPrefix(s.BasePath, "/") || strings.HasSuffix(s.BasePath, "/")) {
		e.add("server.base_path", "%q must start with / and not end with one, e.g. /aigw", s.BasePath)
	}
	if s.MaxRequestBody <= 0 {
		e.add("server.max_request_body", "must be more than 0")
	}
	if s.ReadHeaderTimeout <= 0 {
		e.add("server.read_header_timeout", "must be more than 0")
	}
	if s.RequestBodyTimeout <= 0 {
		e.add("server.request_body_timeout", "must be more than 0")
	}
	if s.WriteTimeout <= 0 {
		e.add("server.write_timeout", "must be more than 0")
	}
	if s.IdleTimeout < 0 {
		e.add("server.idle_timeout", "can't be negative")
	}
	if s.ShutdownGrace < 0 {
		e.add("server.shutdown_grace", "can't be negative")
	}
	for i, p := range s.TrustedProxies {
		if _, err := netip.ParsePrefix(p); err != nil {
			if _, err := netip.ParseAddr(p); err != nil {
				e.add(fmt.Sprintf("server.trusted_proxies[%d]", i), "%q is neither an address nor a CIDR range such as 10.0.0.0/8", p)
			}
		}
	}
	validatePath(e, "server.paths.healthz", s.Paths.Healthz)
	validatePath(e, "server.paths.readyz", s.Paths.Readyz)
	if s.Paths.Healthz == s.Paths.Readyz {
		e.add("server.paths", "healthz and readyz can't share the path %q", s.Paths.Healthz)
	}
	if !slices.Contains([]string{ReadyAnyBackend, ReadyAllBackends, ReadyAlways}, s.Readiness) {
		e.add("server.readiness", "%q isn't one of any_backend, all_backends, always", s.Readiness)
	}
	for i, o := range s.CORS.AllowedOrigins {
		if o == "*" {
			continue
		}
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			e.add(fmt.Sprintf("server.cors.allowed_origins[%d]", i), "%q isn't an origin such as https://chat.example.com, or *", o)
		}
	}
	for i, h := range s.CORS.AllowedHeaders {
		if !headerNameRE.MatchString(h) {
			e.add(fmt.Sprintf("server.cors.allowed_headers[%d]", i), "%q isn't a valid header name", h)
		}
	}
	if s.CORS.MaxAge < 0 {
		e.add("server.cors.max_age", "can't be negative")
	}
}

func validateListen(e *errs, key, addr string) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		e.add(key, "%q isn't an address such as :8080 or 127.0.0.1:8080", addr)
	}
}

func validatePath(e *errs, key, p string) {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " ?#") {
		e.add(key, "%q must be a path starting with /", p)
	}
	if strings.HasPrefix(p, "/v1/") || p == "/v1" {
		e.add(key, "%q is under /v1, which the API uses", p)
	}
}

func (c *Config) validateAuth(e *errs) {
	a := c.Auth
	if a.Realm == "" || strings.ContainsAny(a.Realm, "\"\\\r\n") {
		e.add("auth.realm", "must be set, without quotes, backslashes or line breaks")
	}
	if a.Cache.TTL < 0 {
		e.add("auth.cache.ttl", "can't be negative")
	}
	if a.Cache.MaxEntries < 0 {
		e.add("auth.cache.max_entries", "can't be negative")
	}
	if a.PasswordCheckQueue < 0 {
		e.add("auth.password_check_queue", "can't be negative (0 turns away every check that would wait)")
	}
	if a.PasswordCheckConcurrency < 0 {
		e.add("auth.password_check_concurrency", "can't be negative (0 means the CPUs aigw may use)")
	}
	if a.Anonymous != nil && c.client(a.Anonymous.Client) == nil {
		e.add("auth.anonymous.client", "no client is named %q; name an entry in clients", a.Anonymous.Client)
	}
}

// AnonymousClient returns the name of the client that requests without credentials act as, or "".
func (c *Config) AnonymousClient() string {
	if c.Auth.Anonymous == nil {
		return ""
	}
	return c.Auth.Anonymous.Client
}

func validateHeaderList(e *errs, key string, names []string) {
	seen := map[string]bool{}
	for i, n := range names {
		k := fmt.Sprintf("%s[%d]", key, i)
		validateHeaderName(e, k, n)
		cn := http.CanonicalHeaderKey(n)
		if seen[cn] {
			e.add(k, "%q is listed twice", n)
		}
		seen[cn] = true
	}
}

func validateHeaderName(e *errs, key, name string) {
	if !headerNameRE.MatchString(name) {
		e.add(key, "%q isn't a valid header name", name)
		return
	}
	if slices.Contains(ProtectedHeaders, http.CanonicalHeaderKey(name)) {
		e.add(key, "%s is managed by aigw and can't be configured", http.CanonicalHeaderKey(name))
	}
}

func validatePositive(e *errs, key string, d *Duration, required bool) {
	switch {
	case d == nil && required:
		e.add(key, "must be set")
	case d != nil && *d <= 0:
		e.add(key, "must be more than 0")
	}
}

func validateTimeouts(e *errs, key string, t Timeouts, required bool) {
	validatePositive(e, key+".connect", t.Connect, required)
	validatePositive(e, key+".request", t.Request, required)
	validatePositive(e, key+".stream_idle", t.StreamIdle, required)
}

func validateRetries(e *errs, key string, r Retries, required bool) {
	switch {
	case r.Max == nil && required:
		e.add(key+".max", "must be set")
	case r.Max != nil && (*r.Max < 0 || *r.Max > 100):
		e.add(key+".max", "must be from 0 (no retries) to 100")
	}
	validatePositive(e, key+".initial_backoff", r.InitialBackoff, required)
	validatePositive(e, key+".max_backoff", r.MaxBackoff, required)
	if r.InitialBackoff != nil && r.MaxBackoff != nil && *r.InitialBackoff > *r.MaxBackoff {
		e.add(key, "initial_backoff (%s) is more than max_backoff (%s)", r.InitialBackoff, r.MaxBackoff)
	}
	for i, s := range r.OnStatus {
		if s < 400 || s > 599 {
			e.add(fmt.Sprintf("%s.on_status[%d]", key, i), "%d isn't an HTTP error status from 400 to 599", s)
		}
	}
}

func validatePool(e *errs, key string, p Pool, required bool) {
	check := func(k string, v *int) {
		switch {
		case v == nil && required:
			e.add(key+"."+k, "must be set")
		case v != nil && *v < 0:
			e.add(key+"."+k, "can't be negative (0 means no limit)")
		}
	}
	check("max_idle_conns", p.MaxIdleConns)
	check("max_conns", p.MaxConns)
	validatePositive(e, key+".idle_conn_timeout", p.IdleConnTimeout, required)
}

func validateForwardUsage(e *errs, key, v string, allowEmpty bool) {
	if v == "" && allowEmpty {
		return
	}
	if v != ForwardUsageWhenRequested && v != ForwardUsageAlways {
		e.add(key, "%q isn't one of when_requested, always", v)
	}
}

func validateCaptureMode(e *errs, key, v string) {
	if v == "" {
		return
	}
	if _, err := ParseCaptureMode(v); err != nil {
		e.add(key, "%v", err)
	}
}

func (c *Config) validateClients(e *errs) {
	if len(c.Clients) == 0 && !c.Store.Clients.Enabled {
		e.add("clients", "at least one client is needed (or store.clients.enabled, to make them in the web UI)")
	}
	names, tokens, users := map[string]bool{}, map[string]string{}, map[string]string{}
	anonymous := c.AnonymousClient()
	for i := range c.Clients {
		cl := &c.Clients[i]
		key := fmt.Sprintf("clients[%d]", i)
		if clientNameRE.MatchString(cl.Name) {
			key = fmt.Sprintf("clients[%s]", cl.Name)
		}
		if names[cl.Name] {
			e.add(key+".name", "two clients are named %q", cl.Name)
		}
		names[cl.Name] = true
		if len(cl.BearerTokenHashes) == 0 && cl.Basic == nil && cl.Name != anonymous {
			e.add(key, "has no credential: set bearer_token_hashes or basic")
		}
		for j, h := range cl.BearerTokenHashes {
			if other, ok := tokens[h]; ok && tokenHashRE.MatchString(h) {
				e.add(fmt.Sprintf("%s.bearer_token_hashes[%d]", key, j), "is the same token hash as client %s's", other)
			}
			tokens[h] = cl.Name
		}
		if cl.Basic != nil {
			if other, ok := users[cl.Basic.Username]; ok {
				e.add(key+".basic.username", "%q is client %s's username too", cl.Basic.Username, other)
			}
			users[cl.Basic.Username] = cl.Name
		}
		c.clientFields(e, key+".", cl)
	}
}

// clientFields checks one client's own fields against the config, its keys prefixed: its name, credentials'
// forms, backends, capture mode, body limit, streaming and limits. What it shares with other clients is checked elsewhere.
func (c *Config) clientFields(e *errs, prefix string, cl *Client) {
	if !clientNameRE.MatchString(cl.Name) {
		e.add(prefix+"name", "%q must be letters, digits, '.', '_' or '-', starting with a letter or digit", cl.Name)
	}
	for j, h := range cl.BearerTokenHashes {
		if !tokenHashRE.MatchString(h) {
			e.add(fmt.Sprintf("%sbearer_token_hashes[%d]", prefix, j), "isn't sha256:<64 lowercase hex digits>; make one with `aigw token`")
		}
	}
	if cl.Basic != nil {
		validateBasic(e, prefix+"basic", cl.Basic)
	}
	c.restrictionFields(e, prefix, cl.Backends, cl.Models)
	validateCaptureMode(e, prefix+"capture_content", cl.CaptureContent)
	if cl.MaxRequestBody != nil && *cl.MaxRequestBody <= 0 {
		e.add(prefix+"max_request_body", "must be more than 0")
	}
	if cl.Streaming != nil {
		validateForwardUsage(e, prefix+"streaming.forward_usage", cl.Streaming.ForwardUsage, true)
	}
	c.clientLimits(e, prefix, cl.Limits)
}

// restrictionFields checks what a client may use, its keys prefixed: its backends and its models.
func (c *Config) restrictionFields(e *errs, prefix string, backends []string, models *ModelFilter) {
	if backends != nil {
		if len(backends) == 0 {
			e.add(prefix+"backends", "an empty list would allow nothing; leave the key out to allow every backend, or remove the client")
		}
		seen := map[string]bool{}
		for j, b := range backends {
			k := fmt.Sprintf("%sbackends[%d]", prefix, j)
			if c.backend(b) == nil {
				e.add(k, "no backend is named %q", b)
			}
			if seen[b] {
				e.add(k, "%q is listed twice", b)
			}
			seen[b] = true
		}
	}
	if models != nil {
		c.validateClientModels(e, prefix+"models", models)
	}
}

// CheckClientRestriction checks what a client may use, its backends and its models, as a client's are checked when it's
// saved: the web UI's preview of a draft refuses what a save would, with the same words.
func (c *Config) CheckClientRestriction(backends []string, models *ModelFilter) error {
	var e errs
	c.restrictionFields(&e, "", backends, models)
	return errors.Join(e...)
}

// validateClientModels checks a client's model restriction: lists that say something, and patterns that name a
// backend (one configured, when it's a name and not a glob) and a model, both valid globs. A pattern may name a
// backend the client's backends leave out: it applies again once the client may use the backend.
func (c *Config) validateClientModels(e *errs, key string, f *ModelFilter) {
	switch {
	case f.Include != nil && len(f.Include) == 0:
		e.add(key+".include", "has no entries, which would allow every model: list the patterns the client may use, or remove the key")
	case len(f.Include) == 0 && len(f.Exclude) == 0:
		e.add(key, "has no include or exclude patterns: list some, or remove the key")
	}
	for _, l := range []struct {
		name     string
		patterns []string
	}{{"include", f.Include}, {"exclude", f.Exclude}} {
		for i, p := range l.patterns {
			k := fmt.Sprintf("%s.%s[%d]", key, l.name, i)
			bp, mp, ok := SplitModelPattern(p)
			if !ok {
				e.add(k, "%q doesn't name a backend and a model: write <backend>/<model>, e.g. ollama/gemma*, or */gemma* for every backend", p)
				continue
			}
			_, berr := path.Match(bp, "")
			_, merr := path.Match(mp, "")
			switch {
			case berr != nil || merr != nil:
				e.add(k, "%q isn't a valid glob", p)
			case LiteralBackend(bp) && c.backend(bp) == nil:
				e.add(k, "no backend is named %q", bp)
			}
		}
	}
}

// CheckStoreClient checks a client made in the web UI against the config, as a file client's fields are checked, and
// what the UI may not set: a body limit past server.max_request_body (the server reads that much before it knows the
// client), and content capture (it stays in the file). Uniqueness across clients is the caller's to check. The errors
// name the field without a prefix: backends[1]: no backend is named "x".
func (c *Config) CheckStoreClient(cl *Client) error {
	var e errs
	c.clientFields(&e, "", cl)
	if len(cl.BearerTokenHashes) == 0 && cl.Basic == nil {
		e.add("credentials", "a client needs a token, a Basic username and password, or both")
	}
	if cl.MaxRequestBody != nil && *cl.MaxRequestBody > c.Server.MaxRequestBody {
		e.add("max_request_body", "is more than server.max_request_body (%s), which the server reads before it knows the client: a larger limit needs the config file", c.Server.MaxRequestBody)
	}
	if cl.CaptureContent != "" {
		e.add("capture_content", "can only be set in the config file")
	}
	return errors.Join(e...)
}

func validateBasic(e *errs, key string, b *Basic) {
	if b.Username == "" || strings.Contains(b.Username, ":") {
		e.add(key+".username", "must be set and can't contain ':'")
	}
	// The parser auth uses, so a hash taken here is one auth can check.
	if _, err := ParsePasswordHash(b.PasswordHash); err != nil {
		e.add(key+".password_hash", "%v; make one with `aigw hash`", err)
	}
}

func (c *Config) validateMetrics(e *errs) {
	m := c.Metrics
	if !m.Auth.None && len(m.Auth.BearerTokenHashes) == 0 && m.Auth.Basic == nil {
		e.add("metrics.auth", "set a credential (bearer_token_hashes or basic), or `auth: none` to leave /metrics open")
	}
	for j, h := range m.Auth.BearerTokenHashes {
		if !tokenHashRE.MatchString(h) {
			e.add(fmt.Sprintf("metrics.auth.bearer_token_hashes[%d]", j), "isn't sha256:<64 lowercase hex digits>; make one with `aigw token`")
		}
	}
	if m.Auth.Basic != nil {
		validateBasic(e, "metrics.auth.basic", m.Auth.Basic)
	}
	validatePath(e, "metrics.path", m.Path)
	if m.Listen == "" && (m.Path == c.Server.Paths.Healthz || m.Path == c.Server.Paths.Readyz) {
		e.add("metrics.path", "%q is a probe's path too", m.Path)
	}
	if m.Listen != "" {
		validateListen(e, "metrics.listen", m.Listen)
		if _, port, _ := net.SplitHostPort(m.Listen); m.Listen == c.Server.Listen && port != "0" {
			e.add("metrics.listen", "is server.listen too; leave it out to serve /metrics on the API listener")
		}
	}
	validateBuckets(e, "metrics.buckets.duration", m.Buckets.Duration)
	validateBuckets(e, "metrics.buckets.tokens", m.Buckets.Tokens)
	validateBuckets(e, "metrics.buckets.cost", m.Buckets.Cost)
}

var hostNameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// overlaps reports whether one path is the other or under it.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (c *Config) validateUI(e *errs) {
	u := c.UI
	validatePath(e, "ui.path", u.Path)
	if u.Path == "/" || strings.HasSuffix(u.Path, "/") {
		e.add("ui.path", "%q must not be / or end with one, e.g. /ui", u.Path)
	}
	if u.Listen == "" {
		for _, p := range []struct{ key, path string }{
			{"server.paths.healthz", c.Server.Paths.Healthz}, {"server.paths.readyz", c.Server.Paths.Readyz},
		} {
			if overlaps(u.Path, p.path) {
				e.add("ui.path", "%q overlaps %s (%q) on the API listener", u.Path, p.key, p.path)
			}
		}
		if c.Metrics.Listen == "" && overlaps(u.Path, c.Metrics.Path) {
			e.add("ui.path", "%q overlaps metrics.path (%q) on the API listener", u.Path, c.Metrics.Path)
		}
	} else {
		validateListen(e, "ui.listen", u.Listen)
		_, port, _ := net.SplitHostPort(u.Listen)
		if port != "0" && (u.Listen == c.Server.Listen || u.Listen == c.Metrics.Listen) {
			e.add("ui.listen", "is server.listen or metrics.listen too; leave it out to serve the UI on the API listener")
		}
	}
	for i, h := range u.AllowedHosts {
		if h != "*" && !hostNameRE.MatchString(h) {
			e.add(fmt.Sprintf("ui.allowed_hosts[%d]", i), "%q isn't a host name such as aigw.example.com, or *", h)
		}
	}
	a := u.Auth
	if len(u.AllowedHosts) > 0 && !a.None {
		e.add("ui.allowed_hosts", "applies only with `auth: none`: with users, the UI answers any host name, as logging in is what keeps other sites out")
	}
	if u.Enabled && !a.None && len(a.Users) == 0 {
		e.add("ui.auth", "set users, each with basic or bearer_token_hashes, or `auth: none` to leave the UI open")
	}
	names, tokens, users := map[string]bool{}, map[string]string{}, map[string]string{}
	for i := range a.Users {
		us := &a.Users[i]
		key := fmt.Sprintf("ui.auth.users[%d]", i)
		if !clientNameRE.MatchString(us.Name) {
			e.add(key+".name", "%q must be letters, digits, '.', '_' or '-', starting with a letter or digit", us.Name)
		} else {
			key = fmt.Sprintf("ui.auth.users[%s]", us.Name)
		}
		if names[us.Name] {
			e.add(key+".name", "two UI users are named %q", us.Name)
		}
		names[us.Name] = true
		if len(us.BearerTokenHashes) == 0 && us.Basic == nil {
			e.add(key, "has no credential: set basic (to log in) or bearer_token_hashes (for scripts)")
		}
		for j, h := range us.BearerTokenHashes {
			k := fmt.Sprintf("%s.bearer_token_hashes[%d]", key, j)
			if !tokenHashRE.MatchString(h) {
				e.add(k, "isn't sha256:<64 lowercase hex digits>; make one with `aigw token`")
				continue
			}
			if other, ok := tokens[h]; ok {
				e.add(k, "is the same token hash as UI user %s's", other)
			}
			tokens[h] = us.Name
		}
		if us.Basic != nil {
			validateBasic(e, key+".basic", us.Basic)
			if other, ok := users[us.Basic.Username]; ok {
				e.add(key+".basic.username", "%q is UI user %s's username too", us.Basic.Username, other)
			}
			users[us.Basic.Username] = us.Name
		}
		if us.Role != "" && !slices.Contains(UIRoles, us.Role) {
			e.add(key+".role", "%q isn't one of %s", us.Role, strings.Join(UIRoles, ", "))
		}
	}
	s := a.Session
	if s.IdleTimeout <= 0 {
		e.add("ui.auth.session.idle_timeout", "must be more than 0")
	}
	if s.MaxLifetime <= 0 {
		e.add("ui.auth.session.max_lifetime", "must be more than 0")
	}
	if s.MaxSessions <= 0 {
		e.add("ui.auth.session.max_sessions", "must be more than 0")
	}
	if !slices.Contains([]string{SecureCookieAuto, SecureCookieAlways, SecureCookieNever}, s.SecureCookie) {
		e.add("ui.auth.session.secure_cookie", "%q isn't one of auto, always, never", s.SecureCookie)
	}
	validateTraceLink(e, "ui.links.trace", u.Links.Trace)
	if u.RecentRequests <= 0 {
		e.add("ui.recent_requests", "must be more than 0")
	}
	h := u.History
	if h.Resolution <= 0 {
		e.add("ui.history.resolution", "must be more than 0")
	}
	if h.Window < h.Resolution {
		e.add("ui.history.window", "must be at least the resolution (%s)", h.Resolution)
	}
	st := u.Stream
	if st.Interval <= 0 {
		e.add("ui.stream.interval", "must be more than 0")
	}
	if st.Ping <= 0 {
		e.add("ui.stream.ping", "must be more than 0")
	}
	if st.MaxStreams <= 0 {
		e.add("ui.stream.max_streams", "must be more than 0")
	}
	if st.Buffer <= 0 {
		e.add("ui.stream.buffer", "must be more than 0")
	}
}

// placeholderRE finds {name} placeholders, which JSON in a query (Grafana's Explore) doesn't look like.
var placeholderRE = regexp.MustCompile(`\{[a-z_]+\}`)

// validateTraceLink checks a trace link template: {trace_id} in it, no other placeholder than TracePlaceholders, and
// once they're filled in an http or https URL without credentials.
func validateTraceLink(e *errs, key, tmpl string) {
	if tmpl == "" {
		return
	}
	if !strings.Contains(tmpl, "{trace_id}") {
		e.add(key, "has no {trace_id}, where a request's trace ID goes")
	}
	for _, p := range placeholderRE.FindAllString(tmpl, -1) {
		if !slices.Contains(TracePlaceholders, p) {
			e.add(key, "%s isn't a placeholder it knows (%s)", p, strings.Join(TracePlaceholders, ", "))
		}
	}
	filled := strings.NewReplacer("{trace_id}", "0af7651916cd43dd8448eb211c80319c", "{start_ms}", "1", "{end_ms}", "2").Replace(tmpl)
	u, err := url.Parse(filled)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		e.add(key, "%q isn't an http or https URL", RedactURL(tmpl))
	case u.User != nil:
		e.add(key, "has credentials in it, which every UI user would see: the trace viewer should ask for its own")
	}
}

func validateBuckets(e *errs, key string, b []float64) {
	if len(b) == 0 {
		e.add(key, "needs at least one bucket")
	}
	for i, v := range b {
		if v <= 0 || (i > 0 && v <= b[i-1]) {
			e.add(key, "buckets must be positive and increasing")
			return
		}
	}
}

func (c *Config) validateBackends(e *errs) {
	if len(c.Backends) == 0 {
		e.add("backends", "at least one backend is needed")
	}
	names := map[string]bool{}
	for i := range c.Backends {
		b := &c.Backends[i]
		key := fmt.Sprintf("backends[%d]", i)
		if !backendNameRE.MatchString(b.Name) {
			e.add(key+".name", "%q must be lowercase letters, digits, '_' or '-', starting with a letter or digit (it's the model prefix)", b.Name)
		} else {
			key = fmt.Sprintf("backends[%s]", b.Name)
		}
		if names[b.Name] {
			e.add(key+".name", "two backends are named %q", b.Name)
		}
		names[b.Name] = true
		if len(b.APIs) == 0 {
			e.add(key+".apis", "name at least one API the backend speaks, e.g. openai: { base_url: … }")
		}
		for name, api := range b.APIs {
			k := key + ".apis." + name
			if !slices.Contains(KnownAPIs, name) {
				e.add(k, "unknown API %q (want one of %s)", name, strings.Join(KnownAPIs, ", "))
			}
			validateURL(e, k+".base_url", api.BaseURL, "http", "https")
			if u, err := url.Parse(api.BaseURL); err == nil {
				if u.User != nil {
					// Go would quietly use them as Basic auth, and they'd show in spans and logs from then on.
					e.add(k+".base_url", "%q has credentials in it: put them in auth.basic or auth.bearer, which reads them from a file or variable",
						RedactURL(api.BaseURL))
				}
				if b.TLS != nil && u.Scheme == "http" {
					e.add(key+".tls", "applies only to https, and %s's base_url is http: the TLS settings would be ignored", name)
				}
			}
		}
		if a := b.Auth; a != nil {
			switch {
			case (a.Bearer == nil) == (a.Basic == nil):
				e.add(key+".auth", "set exactly one of bearer or basic")
			case a.Bearer != nil:
				exactlyOne(e, key+".auth.bearer", "token_file", a.Bearer.TokenFile, "token_env", a.Bearer.TokenEnv)
			default:
				if a.Basic.Username == "" {
					e.add(key+".auth.basic.username", "must be set")
				}
				exactlyOne(e, key+".auth.basic", "password_file", a.Basic.PasswordFile, "password_env", a.Basic.PasswordEnv)
			}
		}
		validateTLS(e, key+".tls", b.TLS)
		validateTimeouts(e, key+".timeouts", b.Timeouts, false)
		validateRetries(e, key+".retries", b.Retries, false)
		if b.Retries.InitialBackoff == nil && b.Retries.MaxBackoff != nil && *c.Retries.InitialBackoff > *b.Retries.MaxBackoff {
			e.add(key+".retries.max_backoff", "is less than the global initial_backoff (%s)", c.Retries.InitialBackoff)
		}
		c.validateDiscovery(e, key+".discovery", b)
		validateHeaderList(e, key+".headers.forward_to_backend", b.Headers.ForwardToBackend)
		validateHeaderList(e, key+".headers.forward_to_client", b.Headers.ForwardToClient)
		for name, ref := range b.Headers.Set {
			k := key + ".headers.set." + name
			validateHeaderName(e, k, name)
			exactlyOne(e, k, "value_file", ref.ValueFile, "value_env", ref.ValueEnv)
		}
		validateCaptureMode(e, key+".capture_content", b.CaptureContent)
		validatePool(e, key+".pool", b.Pool, false)
		if b.MaxResponseBody != nil && *b.MaxResponseBody <= 0 {
			e.add(key+".max_response_body", "must be more than 0")
		}
		if b.ProxyURL != "" {
			validateURL(e, key+".proxy_url", b.ProxyURL, "http", "https", "socks5")
		}
		if b.Provider != "" && !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`).MatchString(b.Provider) {
			e.add(key+".provider", "%q must be lowercase letters, digits, '.', '_' or '-'", b.Provider)
		}
		if b.Costs != nil {
			c.validateBackendCosts(e, key+".costs", b)
		}
	}
}

func (c *Config) validateDiscovery(e *errs, key string, b *Backend) {
	d := b.Discovery
	validatePositive(e, key+".interval", d.Interval, false)
	validatePositive(e, key+".timeout", d.Timeout, false)
	for i, p := range append(slices.Clone(d.Include), d.Exclude...) {
		if _, err := path.Match(p, ""); err != nil {
			e.add(key, "pattern %q (#%d) isn't a valid glob", p, i+1)
		}
	}
	if d.Include != nil && len(d.Include) == 0 {
		e.add(key+".include", "has no entries, which would allow every model: list the models the backend serves, or remove the key")
	}
	if d.UnknownModels != "" && d.UnknownModels != UnknownReject && d.UnknownModels != UnknownForward {
		e.add(key+".unknown_models", "%q isn't one of reject, forward", d.UnknownModels)
	}
	enabled := d.Enabled == nil || *d.Enabled
	if enabled && len(d.Models) > 0 {
		e.add(key+".models", "a static model list needs enabled: false; discovery would replace it")
	}
	if !enabled && len(d.Models) == 0 && d.UnknownModels != UnknownForward {
		e.add(key, "with discovery off, list the backend's models, or set unknown_models: forward")
	}
	if !enabled {
		// The filter holds for a static list too: a listed model it leaves out could never be used.
		for i, m := range d.Models {
			if !Listed(d.Include, d.Exclude, m) {
				e.add(fmt.Sprintf("%s.models[%d]", key, i), "%q is left out by include/exclude: drop it from one of them", m)
			}
		}
	}
}

// validateAliases checks what can be known at startup: names, targets, and that a target could ever route. Whether a
// discovered backend lists its target only discovery can tell.
func (c *Config) validateAliases(e *errs) {
	seen := map[string]int{}
	for i, a := range c.Aliases {
		key := fmt.Sprintf("aliases[%d]", i)
		switch {
		case a.Name == "":
			e.add(key+".name", "is empty")
		case strings.TrimSpace(a.Name) != a.Name:
			e.add(key+".name", "%q has whitespace at its start or end", a.Name)
		case strings.IndexFunc(a.Name, unicode.IsControl) >= 0:
			e.add(key+".name", "%q holds a control character", a.Name)
		default:
			if first, dup := seen[a.Name]; dup {
				e.add(key+".name", "alias %q is defined twice (aliases[%d] and aliases[%d])", a.Name, first, i)
			}
			seen[a.Name] = i
			if prefix, _, found := strings.Cut(a.Name, "/"); found && c.backend(prefix) != nil {
				e.add(key+".name", "alias %q would hide backend %s's models: pick a name that doesn't start with %q", a.Name, prefix, prefix+"/")
			}
		}
		if a.Name != "" {
			key = fmt.Sprintf("aliases[%s]", a.Name)
		}
		bName, model, ok := a.Split()
		if !ok {
			e.add(key+".target", "%q isn't <backend>/<model>: name the backend and its model, e.g. ollama/gemma4:e2b", a.Target)
			continue
		}
		b := c.backend(bName)
		if b == nil {
			e.add(key+".target", "backend %q isn't configured", bName)
			continue
		}
		s := c.Settings(b)
		// The filter holds in every mode: a forwarded name it leaves out isn't forwarded.
		if !Listed(s.Include, s.Exclude, model) {
			e.add(key+".target", "backend %s's discovery filter (include/exclude) leaves out %q, so the alias could never route", bName, model)
			continue
		}
		if s.ForwardUnknown {
			continue // any model the filter lets through routes
		}
		if !s.DiscoveryEnabled && !slices.Contains(s.Models, model) {
			e.add(key+".target", "backend %s doesn't list %q (discovery.models) and doesn't forward unknown models", bName, model)
		}
	}
}

// validateCurrency checks a currency is written as an ISO 4217 code. aigw never converts between currencies, only labels
// costs with them, so it checks the form and not the list.
func validateCurrency(e *errs, key, code string, required bool) {
	if code == "" && !required {
		return
	}
	if !currencyRE.MatchString(code) {
		e.add(key, "%q isn't an ISO 4217 code (three capital letters, e.g. USD or EUR)", code)
	}
}

// validateBackendCosts checks a backend's currency and prices: every price a finite number at least 0, input or output
// set, valid globs, and no entry that an earlier one keeps from ever matching.
func (c *Config) validateBackendCosts(e *errs, key string, b *Backend) {
	validateCurrency(e, key+".currency", b.Costs.Currency, false)
	currency := c.Costs.Currency
	if b.Costs.Currency != "" {
		currency = b.Costs.Currency
	}
	seen := map[string]int{}
	catchAll := -1
	for i, p := range b.Costs.Prices {
		k := fmt.Sprintf("%s.prices[%d]", key, i)
		if p.Model == "" {
			e.add(k+".model", "is empty: name a model, or a glob such as \"*\"")
		} else if _, err := path.Match(p.Model, ""); err != nil {
			e.add(k+".model", "%q isn't a valid glob", p.Model)
		}
		if p.Input == nil && p.Output == nil {
			e.add(k, "set input or output (per million tokens, in %s)", currency)
		}
		for name, v := range map[string]*float64{
			"input": p.Input, "output": p.Output, "cache_read": p.CacheRead, "cache_write": p.CacheWrite,
			"reasoning": p.Reasoning, "request": p.Request,
		} {
			switch {
			case v == nil:
			case math.IsNaN(*v) || math.IsInf(*v, 0):
				e.add(k+"."+name, "isn't a finite number")
			case *v < 0:
				e.add(k+"."+name, "%v is negative", *v)
			}
		}
		switch {
		case catchAll >= 0:
			e.add(k, "unreachable: \"*\" at prices[%d] matches every model first", catchAll)
		case p.Model != "":
			if first, dup := seen[p.Model]; dup {
				e.add(k, "unreachable: prices[%d] has the same model %q", first, p.Model)
			}
		}
		if _, dup := seen[p.Model]; !dup {
			seen[p.Model] = i
		}
		if p.Model == "*" && catchAll < 0 {
			catchAll = i
		}
	}
}

func exactlyOne(e *errs, key, aName, a, bName, b string) {
	if (a == "") == (b == "") {
		e.add(key, "set exactly one of %s or %s", aName, bName)
	}
}

func validateURL(e *errs, key, raw string, schemes ...string) {
	u, err := url.Parse(raw)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.Host == "" {
		e.add(key, "%q isn't a %s URL", RedactURL(raw), strings.Join(schemes, " or "))
	}
}

// RedactURL hides a URL's password, for showing it anywhere: a proxy URL may carry one.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if strings.Contains(raw, "@") {
			return "(an unparseable URL with credentials)"
		}
		return raw
	}
	return u.Redacted()
}

func validateTLS(e *errs, key string, t *TLS) {
	if t == nil {
		return
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		e.add(key, "cert_file and key_file go together")
	}
}

func (c *Config) validateTelemetry(e *errs) {
	t := c.Telemetry
	for k := range t.Resource {
		if strings.TrimSpace(k) == "" {
			e.add("telemetry.resource", "attribute names can't be empty")
		}
	}
	validateOTLP(e, "telemetry.otlp", &t.OTLP)
	if t.Traces.OTLP != nil {
		validateOTLP(e, "telemetry.traces.otlp", t.Traces.OTLP)
	}
	if t.Logs.OTLP != nil {
		validateOTLP(e, "telemetry.logs.otlp", t.Logs.OTLP)
	}
	if s := t.Traces.Sampler; s.Type != "" && !slices.Contains(SamplerTypes, s.Type) {
		e.add("telemetry.traces.sampler.type", "%q isn't one of %s", s.Type, strings.Join(SamplerTypes, ", "))
	}
	if r := t.Traces.Sampler.Ratio; r != nil && (*r < 0 || *r > 1) {
		e.add("telemetry.traces.sampler.ratio", "must be from 0 to 1")
	}
	validateBatch(e, "telemetry.traces.batch", t.Traces.Batch)
	validateBatch(e, "telemetry.logs.batch", t.Logs.Batch)
	if t.Logs.DetailsEvents != DetailsContentOnly && t.Logs.DetailsEvents != DetailsAlways {
		e.add("telemetry.logs.details_events", "%q isn't one of content_only, always", t.Logs.DetailsEvents)
	}
	validateCaptureMode(e, "telemetry.capture_content", t.CaptureContent)
	if t.CaptureContentMaxBytes < 0 {
		e.add("telemetry.capture_content_max_bytes", "can't be negative (0 means no cap)")
	}
}

func validateOTLP(e *errs, key string, o *OTLP) {
	if o.Endpoint != "" {
		validateURL(e, key+".endpoint", o.Endpoint, "http", "https")
	}
	if o.Protocol != "" && o.Protocol != ProtocolHTTP && o.Protocol != ProtocolGRPC {
		e.add(key+".protocol", "%q isn't one of http/protobuf, grpc", o.Protocol)
	}
	if o.HeadersFile != "" && o.HeadersEnv != "" {
		e.add(key, "set at most one of headers_file or headers_env")
	}
	validateTLS(e, key+".tls", o.TLS)
	validatePositive(e, key+".timeout", o.Timeout, false)
	if o.Compression != "" && o.Compression != "gzip" && o.Compression != "none" {
		e.add(key+".compression", "%q isn't one of gzip, none", o.Compression)
	}
}

func validateBatch(e *errs, key string, b Batch) {
	if b.MaxQueueSize < 0 {
		e.add(key+".max_queue_size", "can't be negative")
	}
	if b.MaxExportBatchSize < 0 || (b.MaxQueueSize > 0 && b.MaxExportBatchSize > b.MaxQueueSize) {
		e.add(key+".max_export_batch_size", "must be at most max_queue_size")
	}
	if b.ScheduleDelay < 0 {
		e.add(key+".schedule_delay", "can't be negative")
	}
	if b.ExportTimeout < 0 {
		e.add(key+".export_timeout", "can't be negative")
	}
}

func (c *Config) validateStore(e *errs) {
	st := c.Store
	switch st.Driver {
	case "":
		if st.SQLite.Path != "" {
			e.add("store.sqlite.path", "is set, but store.driver isn't sqlite: set store.driver: sqlite to use it, or remove the path")
		}
	case DriverSQLite:
		switch {
		case st.SQLite.Path == "":
			e.add("store.sqlite.path", "must be set with store.driver: sqlite: the database file, on a volume that outlives the container, e.g. /var/lib/aigw/aigw.db")
		case strings.ContainsAny(st.SQLite.Path, "?#"):
			e.add("store.sqlite.path", "can't contain '?' or '#': rename the file")
		}
	default:
		e.add("store.driver", "unknown driver %q (want one of %s, or leave it out for no store)", st.Driver, strings.Join(StoreDrivers, ", "))
	}
	if st.Live.Enabled {
		switch {
		case st.Driver == "":
			e.add("store.live.enabled", "needs a store: set store.driver")
		case !c.UI.Enabled:
			e.add("store.live.enabled", "keeps the web UI's live view: set ui.enabled, or turn it off")
		}
	}
	if !clientNameRE.MatchString(st.Live.Instance) {
		e.add("store.live.instance", "%q must be letters, digits, '.', '_' or '-', starting with a letter or digit", st.Live.Instance)
	}
	if st.Clients.Enabled && st.Driver == "" {
		e.add("store.clients.enabled", "needs a store: set store.driver")
	}
	if st.Clients.MaxClients <= 0 || st.Clients.MaxTokens <= 0 || st.Clients.MaxDescription <= 0 || st.Clients.MaxModelPatterns <= 0 {
		e.add("store.clients", "max_clients, max_tokens, max_description and max_model_patterns must be more than 0")
	}
	if on := st.Spending.Enabled; on != nil && *on && st.Driver == "" {
		e.add("store.spending.enabled", "needs a store: set store.driver, or leave the key out to count spending in memory, where a restart resets it")
	}
	if st.Sessions.Enabled {
		switch {
		case st.Driver == "":
			e.add("store.sessions.enabled", "needs a store: set store.driver")
		case !c.UI.Enabled:
			e.add("store.sessions.enabled", "keeps the web UI's sessions: set ui.enabled, or turn it off")
		case c.UI.Auth.None:
			e.add("store.sessions.enabled", "keeps the web UI's sessions, and with ui.auth: none there are none: turn it off")
		}
	}
	for _, d := range []struct {
		key string
		v   Duration
	}{
		{"store.timeout", st.Timeout},
		{"store.ping_interval", st.PingInterval},
		{"store.ping_timeout", st.PingTimeout},
		{"store.sqlite.busy_timeout", st.SQLite.BusyTimeout},
		{"store.live.flush_interval", st.Live.FlushInterval},
		{"store.live.max_age", st.Live.MaxAge},
		{"store.clients.audit_max_age", st.Clients.AuditMaxAge},
		{"store.spending.flush_interval", st.Spending.FlushInterval},
	} {
		if d.v <= 0 {
			e.add(d.key, "must be more than 0")
		}
	}
}

func (c *Config) validateLogging(e *errs) {
	if _, err := logging.ParseLevels(c.Logging.Level, c.Logging.Levels); err != nil {
		e.add("logging", "%v", err)
	}
	if c.Logging.Format != "json" && c.Logging.Format != "text" {
		e.add("logging.format", "%q isn't one of json, text", c.Logging.Format)
	}
}

// TokenHash returns the config form of a token's hash, sha256:<hex>.
func TokenHash(sum [32]byte) string { return "sha256:" + hex.EncodeToString(sum[:]) }
