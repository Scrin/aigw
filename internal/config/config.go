// Package config is aigw's configuration: the YAML schema, its defaults and its validation. Decoding is strict, so a
// key the schema doesn't know stops startup instead of being ignored.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// DefaultPath is where the config file is read from when neither --config nor AIGW_CONFIG names one.
const DefaultPath = "/etc/aigw/aigw.yaml"

// PathEnv is the environment variable that names the config file when --config doesn't.
const PathEnv = "AIGW_CONFIG"

// Config is the whole configuration file.
type Config struct {
	Server            Server           `yaml:"server"`
	Auth              Auth             `yaml:"auth"`
	Headers           Headers          `yaml:"headers"`
	Timeouts          Timeouts         `yaml:"timeouts"`
	Retries           Retries          `yaml:"retries"`
	Discovery         DiscoveryDefault `yaml:"discovery"`
	Pool              Pool             `yaml:"pool"`
	InjectStreamUsage bool             `yaml:"inject_stream_usage"`
	MaxResponseBody   ByteSize         `yaml:"max_response_body"`
	Routing           Routing          `yaml:"routing"`
	Streaming         Streaming        `yaml:"streaming"`
	Clients           []Client         `yaml:"clients"`
	Metrics           Metrics          `yaml:"metrics"`
	UI                UI               `yaml:"ui"`
	Backends          []Backend        `yaml:"backends"`
	Aliases           []Alias          `yaml:"aliases"`
	Costs             Costs            `yaml:"costs"`
	Limits            Limits           `yaml:"limits"`
	Store             Store            `yaml:"store"`
	Telemetry         Telemetry        `yaml:"telemetry"`
	Logging           Logging          `yaml:"logging"`
}

// Server is the HTTP listener and its limits.
type Server struct {
	Listen             string       `yaml:"listen"`
	BasePath           string       `yaml:"base_path"`
	MaxRequestBody     ByteSize     `yaml:"max_request_body"`
	ReadHeaderTimeout  Duration     `yaml:"read_header_timeout"`
	RequestBodyTimeout Duration     `yaml:"request_body_timeout"`
	WriteTimeout       Duration     `yaml:"write_timeout"`
	IdleTimeout        Duration     `yaml:"idle_timeout"`
	ShutdownGrace      Duration     `yaml:"shutdown_grace"`
	TrustedProxies     []string     `yaml:"trusted_proxies"`
	Paths              Paths        `yaml:"paths"`
	Readiness          string       `yaml:"readiness"`
	TraceHeaders       TraceHeaders `yaml:"trace_headers"`
	CORS               CORS         `yaml:"cors"`
}

// CORS is how browsers on other origins may call the API.
type CORS struct {
	// AllowedOrigins are the origins allowed, or "*" for any; an empty list turns CORS off.
	AllowedOrigins []string `yaml:"allowed_origins"`
	// AllowedHeaders are the request headers allowed; without a list, the headers a preflight asks for are allowed.
	AllowedHeaders []string `yaml:"allowed_headers"`
	// MaxAge is how long browsers may cache a preflight's answer.
	MaxAge Duration `yaml:"max_age"`
}

// Paths are where the probes are served, under the base path.
type Paths struct {
	Healthz string `yaml:"healthz"`
	Readyz  string `yaml:"readyz"`
}

// TraceHeaders switch the trace headers set on every response.
type TraceHeaders struct {
	TraceResponse bool `yaml:"traceresponse"`
	XTraceID      bool `yaml:"x_trace_id"`
}

// The readiness rules.
const (
	ReadyAnyBackend  = "any_backend"
	ReadyAllBackends = "all_backends"
	ReadyAlways      = "always"
)

// Auth is client authentication, shared by every client.
type Auth struct {
	Realm                    string     `yaml:"realm"`
	Cache                    AuthCache  `yaml:"cache"`
	PasswordCheckConcurrency int        `yaml:"password_check_concurrency"`
	PasswordCheckQueue       int        `yaml:"password_check_queue"`
	Anonymous                *Anonymous `yaml:"anonymous"`
}

// AuthCache is the in-memory cache of successful Basic-auth checks.
type AuthCache struct {
	TTL        Duration `yaml:"ttl"`
	MaxEntries int      `yaml:"max_entries"`
}

// Anonymous names the client that requests without credentials act as.
type Anonymous struct {
	Client string `yaml:"client"`
}

// Headers are the extra headers forwarded for every backend; a backend's own lists add to these.
type Headers struct {
	ForwardToBackend []string `yaml:"forward_to_backend"`
	ForwardToClient  []string `yaml:"forward_to_client"`
}

// Timeouts bound calls to a backend. In a backend's settings an unset value inherits the global one.
type Timeouts struct {
	Connect    *Duration `yaml:"connect"`
	Request    *Duration `yaml:"request"`
	StreamIdle *Duration `yaml:"stream_idle"`
}

// Retries are how failed backend calls are retried. In a backend's settings an unset value inherits the global one.
type Retries struct {
	Max            *int      `yaml:"max"`
	InitialBackoff *Duration `yaml:"initial_backoff"`
	MaxBackoff     *Duration `yaml:"max_backoff"`
	OnStatus       []int     `yaml:"on_status"`
}

// DiscoveryDefault is the discovery settings every backend inherits.
type DiscoveryDefault struct {
	Interval *Duration `yaml:"interval"`
	Timeout  *Duration `yaml:"timeout"`
}

// Pool is the connection pool to a backend. In a backend's settings an unset value inherits the global one.
type Pool struct {
	MaxIdleConns    *int      `yaml:"max_idle_conns"`
	MaxConns        *int      `yaml:"max_conns"`
	IdleConnTimeout *Duration `yaml:"idle_conn_timeout"`
}

// Routing decides where requests go and how responses name models.
type Routing struct {
	DefaultBackend       string `yaml:"default_backend"`
	RewriteResponseModel bool   `yaml:"rewrite_response_model"`
	RewriteOwnedBy       bool   `yaml:"rewrite_owned_by"`
}

// Streaming is how streams are presented to clients.
type Streaming struct {
	ForwardUsage string `yaml:"forward_usage"`
}

// The forward_usage choices.
const (
	ForwardUsageWhenRequested = "when_requested"
	ForwardUsageAlways        = "always"
)

// Client is one named client of the API.
type Client struct {
	Name              string           `yaml:"name"`
	BearerTokenHashes []string         `yaml:"bearer_token_hashes"`
	Basic             *Basic           `yaml:"basic"`
	Backends          []string         `yaml:"backends"`
	Models            *ModelFilter     `yaml:"models"`
	CaptureContent    string           `yaml:"capture_content"`
	MaxRequestBody    *ByteSize        `yaml:"max_request_body"`
	Streaming         *ClientStreaming `yaml:"streaming"`
	Costs             *ClientCosts     `yaml:"costs"`
	Limits            *ClientLimits    `yaml:"limits"`
}

// ModelFilter is a client's model restriction: patterns <backend>/<model> a model must match one of (any model, when
// there are none) and none of which it may match. A model it leaves out doesn't exist for the client.
type ModelFilter struct {
	Include []string `yaml:"include"`
	Exclude []string `yaml:"exclude"`
}

// ClientCosts overrides the cost settings for one client.
type ClientCosts struct {
	Responses *bool `yaml:"responses"`
}

// ClientStreaming overrides the streaming settings for one client.
type ClientStreaming struct {
	ForwardUsage string `yaml:"forward_usage"`
}

// Basic is a Basic-auth user: a username and an argon2id password hash.
type Basic struct {
	Username     string `yaml:"username"`
	PasswordHash string `yaml:"password_hash"`
}

// Metrics is the /metrics endpoint and how metrics are shaped.
type Metrics struct {
	Auth             MetricsAuth  `yaml:"auth"`
	Path             string       `yaml:"path"`
	Listen           string       `yaml:"listen"`
	NativeHistograms bool         `yaml:"native_histograms"`
	Labels           MetricLabels `yaml:"labels"`
	Buckets          Buckets      `yaml:"buckets"`
}

// MetricsAuth is the /metrics credential, or `none` for an explicit opt-out.
type MetricsAuth struct {
	BearerTokenHashes []string `yaml:"bearer_token_hashes"`
	Basic             *Basic   `yaml:"basic"`
	// None is set by `auth: none`.
	None bool `yaml:"-"`
}

// UnmarshalYAML takes `none` or a credential block. It uses the function form, which keeps the decoder strict.
func (m *MetricsAuth) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		if s != "none" {
			return fmt.Errorf("metrics.auth is a credential block or `none`, not %q", s)
		}
		*m = MetricsAuth{None: true}
		return nil
	}
	type plain MetricsAuth
	var p plain
	if err := unmarshal(&p); err != nil {
		return err
	}
	*m = MetricsAuth(p)
	return nil
}

// MarshalYAML writes `none` for the opt-out.
func (m MetricsAuth) MarshalYAML() (any, error) {
	if m.None {
		return "none", nil
	}
	type plain MetricsAuth
	return plain(m), nil
}

// UI is the web UI: whether it's served, where, and who may use it.
type UI struct {
	Enabled bool `yaml:"enabled"`
	// Path is where the UI is served: under the base path on the API listener, or at the root of its own listener.
	Path string `yaml:"path"`
	// Listen is a listener of the UI's own; "" serves it on the API listener.
	Listen string `yaml:"listen"`
	// RootRedirect sends a browser that opens the API listener's root to the UI.
	RootRedirect bool `yaml:"root_redirect"`
	// AllowedHosts are the host names a UI without auth answers besides IP addresses, localhost and dotless names.
	AllowedHosts []string `yaml:"allowed_hosts"`
	Auth         UIAuth   `yaml:"auth"`
	Links        UILinks  `yaml:"links"`
	// RecentRequests is how many finished requests the live view keeps.
	RecentRequests int       `yaml:"recent_requests"`
	History        UIHistory `yaml:"history"`
	Stream         UIStream  `yaml:"stream"`
}

// UILinks are links from the UI into other tools.
type UILinks struct {
	// Trace is a URL template for a request's trace: {trace_id}, and optionally {start_ms} and {end_ms}.
	Trace string `yaml:"trace"`
}

// TracePlaceholders are the placeholders ui.links.trace may use.
var TracePlaceholders = []string{"{trace_id}", "{start_ms}", "{end_ms}"}

// UIHistory is the window the live view's charts and rates cover, and its slots.
type UIHistory struct {
	Window     Duration `yaml:"window"`
	Resolution Duration `yaml:"resolution"`
}

// UIStream is how the live view's stream paces itself and what it may cost.
type UIStream struct {
	// Interval is the most often a stream sends changes to requests.
	Interval Duration `yaml:"interval"`
	// Ping is how long a stream may say nothing before it sends a ping.
	Ping Duration `yaml:"ping"`
	// MaxStreams is the most streams open at once.
	MaxStreams int `yaml:"max_streams"`
	// Buffer is how many frames a stream may fall behind before it's ended.
	Buffer int `yaml:"buffer"`
}

// UIMount is the path the UI is served at: ui.path under the base path on the API listener, or ui.path itself on the
// UI's own listener.
func (c *Config) UIMount() string {
	if c.UI.Listen != "" {
		return c.UI.Path
	}
	return c.Server.BasePath + c.UI.Path
}

// UIAuth is who may use the UI: named users, or `none` for an explicit opt-out.
type UIAuth struct {
	Users   []UIUser  `yaml:"users"`
	Session UISession `yaml:"session"`
	// None is set by `auth: none`.
	None bool `yaml:"-"`
}

// UnmarshalYAML takes `none` or a block of users and session settings, keeping the defaults the block leaves out. It
// uses the function form, which keeps the decoder strict.
func (a *UIAuth) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		if s != "none" {
			return fmt.Errorf("ui.auth is a block of users or `none`, not %q", s)
		}
		a.None, a.Users = true, nil
		return nil
	}
	type plain UIAuth
	p := plain(*a)
	if err := unmarshal(&p); err != nil {
		return err
	}
	*a = UIAuth(p)
	return nil
}

// MarshalYAML writes `none` for the opt-out.
func (a UIAuth) MarshalYAML() (any, error) {
	if a.None {
		return "none", nil
	}
	type plain UIAuth
	return plain(a), nil
}

// UIUser is one person who may use the UI: a name, a password and optionally tokens, and a role.
type UIUser struct {
	Name              string   `yaml:"name"`
	Basic             *Basic   `yaml:"basic"`
	BearerTokenHashes []string `yaml:"bearer_token_hashes"`
	// Role is what the user may do; "" is RoleViewer.
	Role string `yaml:"role"`
}

// The UI roles. A viewer sees everything and changes nothing; an admin may also manage clients (store.clients) and
// reset the kept live view. admin is given on purpose: no user gains it by an upgrade.
const (
	RoleViewer = "viewer"
	RoleAdmin  = "admin"
)

// UIRoles lists the roles.
var UIRoles = []string{RoleViewer, RoleAdmin}

// EffectiveRole is the user's role, the default filled in.
func (u UIUser) EffectiveRole() string {
	if u.Role == "" {
		return RoleViewer
	}
	return u.Role
}

// UISession is how long a login lasts and how its cookie is set.
type UISession struct {
	IdleTimeout  Duration `yaml:"idle_timeout"`
	MaxLifetime  Duration `yaml:"max_lifetime"`
	MaxSessions  int      `yaml:"max_sessions"`
	SecureCookie string   `yaml:"secure_cookie"`
}

// The secure_cookie choices.
const (
	SecureCookieAuto   = "auto"
	SecureCookieAlways = "always"
	SecureCookieNever  = "never"
)

// MetricLabels switch the labels that drive cardinality. A label switched off is left empty, which Prometheus treats
// as absent.
type MetricLabels struct {
	Client bool `yaml:"client"`
	Model  bool `yaml:"model"`
	Alias  bool `yaml:"alias"`
}

// Buckets are the histogram buckets: durations in seconds and token counts.
type Buckets struct {
	Duration []float64 `yaml:"duration"`
	Tokens   []float64 `yaml:"tokens"`
	Cost     []float64 `yaml:"cost"`
}

// Backend is one backend: a server that speaks one or more APIs.
type Backend struct {
	Name              string           `yaml:"name"`
	APIs              map[string]API   `yaml:"apis"`
	Auth              *BackendAuth     `yaml:"auth"`
	TLS               *TLS             `yaml:"tls"`
	Timeouts          Timeouts         `yaml:"timeouts"`
	Retries           Retries          `yaml:"retries"`
	Discovery         BackendDiscovery `yaml:"discovery"`
	Headers           BackendHeaders   `yaml:"headers"`
	CaptureContent    string           `yaml:"capture_content"`
	InjectStreamUsage *bool            `yaml:"inject_stream_usage"`
	MaxResponseBody   *ByteSize        `yaml:"max_response_body"`
	Pool              Pool             `yaml:"pool"`
	ProxyURL          string           `yaml:"proxy_url"`
	Provider          string           `yaml:"provider"`
	Costs             *BackendCosts    `yaml:"costs"`
}

// Costs is cost tracking: whether aigw prices calls, whether clients see costs, and the default currency.
type Costs struct {
	Enabled   bool   `yaml:"enabled"`
	Responses bool   `yaml:"responses"`
	Currency  string `yaml:"currency"`
}

// BackendCosts are one backend's currency and prices.
type BackendCosts struct {
	Currency string  `yaml:"currency"`
	Prices   []Price `yaml:"prices"`
}

// Price is the price of the models matching Model, per million tokens (Request per call), in the backend's currency.
// Unset prices take their defaults: cache reads and writes the input price, reasoning the output price, Request 0.
type Price struct {
	Model      string   `yaml:"model"`
	Input      *float64 `yaml:"input,omitempty"`
	Output     *float64 `yaml:"output,omitempty"`
	CacheRead  *float64 `yaml:"cache_read,omitempty"`
	CacheWrite *float64 `yaml:"cache_write,omitempty"`
	Reasoning  *float64 `yaml:"reasoning,omitempty"`
	Request    *float64 `yaml:"request,omitempty"`
}

// API is how a backend is reached through one API.
type API struct {
	BaseURL string `yaml:"base_url"`
}

// BackendAuth is how aigw authenticates to a backend: a bearer token or Basic auth, secrets from a file or env var.
type BackendAuth struct {
	Bearer *BearerAuth   `yaml:"bearer"`
	Basic  *BackendBasic `yaml:"basic"`
}

// BearerAuth is a bearer token read from a file or an environment variable.
type BearerAuth struct {
	TokenFile string `yaml:"token_file"`
	TokenEnv  string `yaml:"token_env"`
}

// BackendBasic is a Basic-auth user whose password is read from a file or an environment variable.
type BackendBasic struct {
	Username     string `yaml:"username"`
	PasswordFile string `yaml:"password_file"`
	PasswordEnv  string `yaml:"password_env"`
}

// TLS is the client TLS for a connection to a backend or an OTLP endpoint.
type TLS struct {
	CAFile             string `yaml:"ca_file"`
	CertFile           string `yaml:"cert_file"`
	KeyFile            string `yaml:"key_file"`
	ServerName         string `yaml:"server_name"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"`
}

// Alias is a model name that resolves to a target model, named <backend>/<model> as a direct request names it.
type Alias struct {
	Name   string `yaml:"name"`
	Target string `yaml:"target"`
}

// Split splits the alias's target on its first '/' into backend and model.
func (a Alias) Split() (backend, model string, ok bool) {
	b, m, found := strings.Cut(a.Target, "/")
	return b, m, found && b != "" && m != ""
}

// BackendDiscovery is how a backend's models are found.
type BackendDiscovery struct {
	Enabled       *bool     `yaml:"enabled"`
	Interval      *Duration `yaml:"interval"`
	Timeout       *Duration `yaml:"timeout"`
	Include       []string  `yaml:"include"`
	Exclude       []string  `yaml:"exclude"`
	Models        []string  `yaml:"models"`
	UnknownModels string    `yaml:"unknown_models"`
}

// The unknown_models choices.
const (
	UnknownReject  = "reject"
	UnknownForward = "forward"
)

// BackendHeaders are a backend's extra headers.
type BackendHeaders struct {
	ForwardToBackend []string             `yaml:"forward_to_backend"`
	ForwardToClient  []string             `yaml:"forward_to_client"`
	Set              map[string]SecretRef `yaml:"set"`
}

// SecretRef is a value read from a file or an environment variable, never written inline.
type SecretRef struct {
	ValueFile string `yaml:"value_file"`
	ValueEnv  string `yaml:"value_env"`
}

// Store is where aigw keeps state across restarts, if anywhere. Without a driver there's no store, and aigw is as
// stateless as ever; with one, aigw runs only while its store works.
type Store struct {
	// Driver is the kind of store: "" for none, or sqlite.
	Driver string `yaml:"driver"`
	// Timeout bounds each store operation.
	Timeout Duration `yaml:"timeout"`
	// PingInterval is how often the store is checked; PingTimeout how long a check may take before it counts as failed.
	PingInterval Duration      `yaml:"ping_interval"`
	PingTimeout  Duration      `yaml:"ping_timeout"`
	SQLite       StoreSQLite   `yaml:"sqlite"`
	Live         StoreLive     `yaml:"live"`
	Sessions     StoreSessions `yaml:"sessions"`
	Clients      StoreClients  `yaml:"clients"`
	Spending     StoreSpending `yaml:"spending"`
}

// StoreClients lets admins make clients in the web UI, kept in the store and in force at once.
type StoreClients struct {
	Enabled bool `yaml:"enabled"`
	// MaxClients bounds the store's clients, and with them the metrics' series.
	MaxClients int `yaml:"max_clients"`
	// MaxTokens bounds one client's tokens; MaxDescription its description, token labels and model patterns, in
	// characters.
	MaxTokens      int `yaml:"max_tokens"`
	MaxDescription int `yaml:"max_description"`
	// MaxModelPatterns bounds one client's model patterns, include and exclude together.
	MaxModelPatterns int `yaml:"max_model_patterns"`
	// AuditMaxAge is how long the audit of changes to clients is kept.
	AuditMaxAge Duration `yaml:"audit_max_age"`
}

// StoreLive keeps the web UI's live view across restarts: the recent requests, the totals and the history.
type StoreLive struct {
	Enabled bool `yaml:"enabled"`
	// Instance is the name this aigw's view is kept under, and its sessions; it matters when instances share a store.
	Instance string `yaml:"instance"`
	// FlushInterval is how often what changed is saved: the most a crash can lose.
	FlushInterval Duration `yaml:"flush_interval"`
	// MaxAge is how long a finished request is kept at most.
	MaxAge Duration `yaml:"max_age"`
	// ClientDetails keeps client addresses and user agents in the saved requests.
	ClientDetails bool `yaml:"client_details"`
}

// StoreSessions keeps the web UI's sessions across a clean restart.
type StoreSessions struct {
	Enabled bool `yaml:"enabled"`
}

// StoreSpending keeps what clients spent across restarts, so their spending limits hold over one.
type StoreSpending struct {
	// Enabled is whether it's kept; unset is on with a store.
	Enabled *bool `yaml:"enabled"`
	// FlushInterval is how often what was spent is saved: the most a crash can lose.
	FlushInterval Duration `yaml:"flush_interval"`
}

// The store drivers.
const DriverSQLite = "sqlite"

// StoreDrivers lists the drivers, as the docs and error messages name them.
var StoreDrivers = []string{DriverSQLite}

// StoreSQLite is the SQLite store: one file, which one aigw at a time holds.
type StoreSQLite struct {
	Path string `yaml:"path"`
	// BusyTimeout is how long a write waits for SQLite's own lock before it fails.
	BusyTimeout Duration `yaml:"busy_timeout"`
}

// Telemetry is the OTLP export of traces and logs, and content capture.
type Telemetry struct {
	Resource               map[string]string `yaml:"resource"`
	OTLP                   OTLP              `yaml:"otlp"`
	Traces                 Traces            `yaml:"traces"`
	Logs                   Logs              `yaml:"logs"`
	CaptureContent         string            `yaml:"capture_content"`
	CaptureContentMaxBytes ByteSize          `yaml:"capture_content_max_bytes"`
}

// OTLP is a connection to an OTLP endpoint. Unset values are filled from the OTEL_EXPORTER_OTLP_* variables.
type OTLP struct {
	Endpoint    string    `yaml:"endpoint"`
	Protocol    string    `yaml:"protocol"`
	HeadersFile string    `yaml:"headers_file"`
	HeadersEnv  string    `yaml:"headers_env"`
	TLS         *TLS      `yaml:"tls"`
	Timeout     *Duration `yaml:"timeout"`
	Compression string    `yaml:"compression"`
}

// The OTLP protocols.
const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

// Traces is the trace export.
type Traces struct {
	Enabled        *bool   `yaml:"enabled"`
	Sampler        Sampler `yaml:"sampler"`
	Discovery      bool    `yaml:"discovery"`
	Probes         bool    `yaml:"probes"`
	MetricsScrapes bool    `yaml:"metrics_scrapes"`
	UI             bool    `yaml:"ui"`
	Store          bool    `yaml:"store"`
	Batch          Batch   `yaml:"batch"`
	OTLP           *OTLP   `yaml:"otlp"`
}

// Sampler decides which traces are recorded. Its types mirror OTEL_TRACES_SAMPLER.
type Sampler struct {
	Type  string   `yaml:"type"`
	Ratio *float64 `yaml:"ratio"`
}

// The sampler types.
var SamplerTypes = []string{
	"always_on", "always_off", "traceidratio", "parentbased_always_on", "parentbased_always_off", "parentbased_traceidratio",
}

// Batch is a batch processor's settings, for spans or log records. Unset values (0) are filled from the OTEL_BSP_* or
// OTEL_BLRP_* variables, else OpenTelemetry's defaults.
type Batch struct {
	MaxQueueSize       int      `yaml:"max_queue_size"`
	MaxExportBatchSize int      `yaml:"max_export_batch_size"`
	ScheduleDelay      Duration `yaml:"schedule_delay"`
	ExportTimeout      Duration `yaml:"export_timeout"`
}

// Logs is the OTLP log export: GenAI events and, optionally, aigw's own log lines.
type Logs struct {
	Enabled       *bool  `yaml:"enabled"`
	AppLogs       bool   `yaml:"app_logs"`
	DetailsEvents string `yaml:"details_events"`
	Batch         Batch  `yaml:"batch"`
	OTLP          *OTLP  `yaml:"otlp"`
}

// The details_events choices.
const (
	DetailsContentOnly = "content_only"
	DetailsAlways      = "always"
)

// Logging is aigw's own log lines.
type Logging struct {
	Level       string            `yaml:"level"`
	Format      string            `yaml:"format"`
	Levels      map[string]string `yaml:"levels"`
	RequestLine bool              `yaml:"request_line"`
}

// Default returns the configuration with every default filled in. Decoding a file into it overrides what the file sets.
func Default() *Config {
	return &Config{
		Server: Server{
			Listen:            ":8080",
			MaxRequestBody:    32 << 20,
			ReadHeaderTimeout: Duration(10 * time.Second),
			// A whole request body, up to max_request_body, over a slow link: 32 MiB at 1 Mbit/s takes about 4.5
			// minutes.
			RequestBodyTimeout: Duration(5 * time.Minute),
			// As long as a stream may sit idle upstream (timeouts.stream_idle): a client that reads nothing for that
			// long has stopped reading.
			WriteTimeout:  Duration(2 * time.Minute),
			IdleTimeout:   Duration(2 * time.Minute),
			ShutdownGrace: Duration(30 * time.Second),
			Paths:         Paths{Healthz: "/healthz", Readyz: "/readyz"},
			Readiness:     ReadyAnyBackend,
			TraceHeaders:  TraceHeaders{TraceResponse: true, XTraceID: true},
			CORS:          CORS{AllowedOrigins: []string{"*"}, MaxAge: Duration(10 * time.Minute)},
		},
		Auth: Auth{
			Realm: "aigw", Cache: AuthCache{TTL: Duration(5 * time.Minute), MaxEntries: 10000},
			// Checks waiting for a slot, at most: past it, a flood is turned away instead of queuing without bound.
			// With a check taking some 50 ms, 64 waiting keep a login's wait under a second on four cores.
			PasswordCheckQueue: 64,
		},
		Timeouts: Timeouts{
			Connect: Dur(10 * time.Second), Request: Dur(10 * time.Minute), StreamIdle: Dur(2 * time.Minute),
		},
		Retries: Retries{
			Max: ptr(3), InitialBackoff: Dur(500 * time.Millisecond), MaxBackoff: Dur(10 * time.Second),
			OnStatus: []int{429, 502, 503, 504},
		},
		Discovery:         DiscoveryDefault{Interval: Dur(60 * time.Second), Timeout: Dur(10 * time.Second)},
		Pool:              Pool{MaxIdleConns: ptr(32), MaxConns: ptr(0), IdleConnTimeout: Dur(90 * time.Second)},
		InjectStreamUsage: true,
		// A response that isn't streamed is read whole before it's passed on, so it needs a bound. 128 MiB holds an
		// embeddings batch of 2048 inputs at 3072 dimensions written as JSON numbers (about 60 MiB), twice over.
		MaxResponseBody: 128 << 20,
		Routing:         Routing{RewriteResponseModel: true, RewriteOwnedBy: true},
		Streaming:       Streaming{ForwardUsage: ForwardUsageWhenRequested},
		Metrics: Metrics{
			Path:   "/metrics",
			Labels: MetricLabels{Client: true, Model: true, Alias: true},
			Buckets: Buckets{
				Duration: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
				Tokens:   []float64{16, 64, 256, 1024, 4096, 16384, 65536, 262144},
				// A hundredth of a cent to ten units of the currency per call, a decade apart.
				Cost: []float64{0.00001, 0.0001, 0.001, 0.01, 0.1, 1, 10},
			},
		},
		UI: UI{
			Path: "/ui", RootRedirect: true,
			Auth: UIAuth{Session: UISession{
				// A working day without logging in again.
				IdleTimeout: Duration(8 * time.Hour),
				// A week: bounds how long a stolen cookie works, even while its page stays open.
				MaxLifetime: Duration(7 * 24 * time.Hour),
				// Bounds the memory logins can take, far above any team's number of open browsers.
				MaxSessions: 1000,
				// Secure behind an HTTPS proxy, still usable over plain HTTP on a trusted network.
				SecureCookie: SecureCookieAuto,
			}},
			// Minutes of a busy gateway's calls, some 0.5 MB, and a first frame a page loads quickly.
			RecentRequests: 1000,
			// Long enough to see a trend, short enough that Grafana is where longer questions go; charts that move every
			// second, 900 slots a series.
			History: UIHistory{Window: Duration(15 * time.Minute), Resolution: Duration(time.Second)},
			Stream: UIStream{
				// Changes show within a tenth of a second, while a gateway relaying thousands of chunks a second costs
				// ten frames a second.
				Interval: Duration(100 * time.Millisecond),
				// Well inside nginx's 60-second read timeout, and the page sees the stream is alive.
				Ping: Duration(15 * time.Second),
				// A team's open pages, while bounding what a flood of streams costs in first frames and queues.
				MaxStreams: 32,
				// Over six seconds of frames at the interval: a page is cut off only when it's really behind.
				Buffer: 64,
			},
		},
		Telemetry: Telemetry{
			Traces:                 Traces{Discovery: true},
			Logs:                   Logs{DetailsEvents: DetailsContentOnly},
			CaptureContentMaxBytes: 64 << 10,
		},
		// US dollars by default: OpenRouter reports costs in them, and clients that show its costs assume them.
		Costs: Costs{Enabled: true, Responses: true, Currency: "USD"},
		// The same days wherever aigw runs, and whatever daylight saving does.
		Limits: Limits{TimeZone: "UTC"},
		Store: Store{
			// Far above what a healthy local disk needs for any one operation, short enough that a hung store shows.
			Timeout: Duration(10 * time.Second),
			// aigw refuses requests while its store is down, so a failure must show quickly; one tiny write each time.
			PingInterval: Duration(5 * time.Second),
			// A heartbeat write takes milliseconds on a healthy disk; one unanswered after 5 s means the store isn't
			// keeping up.
			PingTimeout: Duration(5 * time.Second),
			// How long a write waits for SQLite's own lock, as during a checkpoint, before it fails.
			SQLite: StoreSQLite{BusyTimeout: Duration(5 * time.Second)},
			Live: StoreLive{
				Instance: "default",
				// The most a crash can lose; a save every 5 s is one small transaction at any traffic.
				FlushInterval: Duration(5 * time.Second),
				// A quiet gateway's last requests over a long weekend, and a bound on how long client addresses stay.
				MaxAge: Duration(7 * 24 * time.Hour),
				// The requests as the UI shows them.
				ClientDetails: true,
			},
			Clients: StoreClients{
				// Far above what one team manages by hand, and a bound on the series in /metrics.
				MaxClients: 1000,
				// Room for rotation and a few parallel deployments.
				MaxTokens: 10,
				// A sentence or two about who uses the client.
				MaxDescription: 500,
				// Far above a hand-kept list, and a bound on the matching each of the client's requests and model
				// lists does.
				MaxModelPatterns: 100,
				// A year of who changed what, the period audits usually ask about.
				AuditMaxAge: Duration(365 * 24 * time.Hour),
			},
			// What a crash loses is spent for nothing, so it's short; a save writes a few rows, and only when something
			// was spent.
			Spending: StoreSpending{FlushInterval: Duration(time.Second)},
		},
		Logging: Logging{Level: "info", Format: "json", RequestLine: true},
	}
}

// Load reads and validates the config file at path.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the config file: %w", err)
	}
	cfg, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes a config file over the defaults and validates it.
func Parse(b []byte) (*Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decoding: %w", err)
	}
	if err := errors.Join(emptyRestrictions(b), cfg.Validate()); err != nil {
		return nil, err
	}
	return cfg, nil
}

// emptyRestrictions finds restrictions whose key is there but empty: a YAML null, as when every entry is commented
// out. It decodes to no list, the same as leaving the key out, which allows everything: a restriction would fail
// open. The decoded config can't tell the two apart, so this reads the document itself. It covers a client's
// backends, models, models.include and limits, and a backend's discovery.include.
func emptyRestrictions(b []byte) error {
	var root yaml.Node
	_ = yaml.Unmarshal(b, &root) // the strict decoder has already accepted the document
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	doc := root.Content[0]
	var errs []error
	for i := 0; i+1 < len(doc.Content); i += 2 {
		list := doc.Content[i].Value
		if (list != "clients" && list != "backends") || doc.Content[i+1].Kind != yaml.SequenceNode {
			continue
		}
		for j, item := range doc.Content[i+1].Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			key := fmt.Sprintf("%s[%d]", list, j)
			if name := mapValue(item, "name"); name != nil && name.Value != "" {
				key = list + "[" + name.Value + "]"
			}
			empty := func(n *yaml.Node) bool { return n != nil && n.ShortTag() == "!!null" }
			if list == "backends" {
				if d := mapValue(item, "discovery"); d != nil && empty(mapValue(d, "include")) {
					errs = append(errs, fmt.Errorf("%s.discovery.include: has no entries, which would allow every model: list the models the backend serves, or remove the key", key))
				}
				continue
			}
			if empty(mapValue(item, "backends")) {
				errs = append(errs, fmt.Errorf("%s.backends: has no entries, which would allow every backend: list the backends the client may use, or remove the key to allow every one", key))
			}
			m := mapValue(item, "models")
			switch {
			case empty(m):
				errs = append(errs, fmt.Errorf("%s.models: has no entries, which would allow every model: list include or exclude patterns, or remove the key", key))
			case m != nil && empty(mapValue(m, "include")):
				errs = append(errs, fmt.Errorf("%s.models.include: has no entries, which would allow every model: list the patterns the client may use, or remove the key", key))
			}
			noLimit := func(n *yaml.Node, at, set string) bool {
				if empty(n) {
					errs = append(errs, fmt.Errorf("%s.%s: has no entries, which would mean no limit: set %s, or remove the key", key, at, set))
				}
				return n == nil || empty(n)
			}
			l := mapValue(item, "limits")
			if noLimit(l, "limits", "limits.spending") {
				continue
			}
			sp := mapValue(l, "spending")
			if noLimit(sp, "limits.spending", "daily, weekly or monthly") {
				continue
			}
			for _, w := range []string{WindowDaily, WindowWeekly, WindowMonthly} {
				noLimit(mapValue(sp, w), "limits.spending."+w, "amounts by currency, e.g. { EUR: 1 }")
			}
		}
	}
	return errors.Join(errs...)
}

// mapValue is the value of a key in a YAML mapping, or nil when it isn't one or lacks the key.
func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for k := 0; k+1 < len(n.Content); k += 2 {
		if n.Content[k].Value == key {
			return n.Content[k+1]
		}
	}
	return nil
}

// ResolvePath returns the config file to read: the flag's value, else AIGW_CONFIG, else the default path.
func ResolvePath(flag string, getenv func(string) string) string {
	if flag != "" {
		return flag
	}
	if p := getenv(PathEnv); p != "" {
		return p
	}
	return DefaultPath
}
