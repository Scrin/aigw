// Package telemetry is aigw's OpenTelemetry: the tracer and the GenAI event logger, the operator's sampler, W3C
// propagation, the attribute and event names from the GenAI conventions, and the OTLP export of spans and log
// records. Its settings come from the config file first; the standard OTEL_* variables fill what the file leaves
// unset (decided: the config wins).
package telemetry

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Scrin/aigw/internal/config"
)

// The paths OTLP/HTTP takes each signal at, under an endpoint's base URL.
const (
	TracesPath = "/v1/traces"
	LogsPath   = "/v1/logs"
)

// The sources a setting can come from, as `aigw check-config` names them.
const (
	SourceConfig  = "config"
	SourceEnv     = "env"
	SourceDefault = "default"
)

// Endpoint is one signal's OTLP connection.
type Endpoint struct {
	// URL is where the signal is sent: for http/protobuf the full URL with the signal's path, for gRPC the base URL.
	URL         string
	Protocol    string
	Headers     map[string]string
	TLS         config.TLS
	Timeout     time.Duration
	Compression string
}

// Batch is a batch processor's effective settings.
type Batch struct {
	MaxQueueSize, MaxExportBatchSize int
	ScheduleDelay, ExportTimeout     time.Duration
}

// Settings are the telemetry settings in effect.
type Settings struct {
	TracesEnabled bool
	Traces        Endpoint
	TraceBatch    Batch
	Sampler       string
	Ratio         float64
	Propagators   []string

	LogsEnabled bool
	Logs        Endpoint
	LogBatch    Batch
	AppLogs     bool

	Resource       map[string]string
	CaptureContent config.CaptureMode
	// CaptureContentInvalid is an OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT value that wasn't a mode; the
	// conventions ask for NO_CONTENT then, and aigw warns at startup.
	CaptureContentInvalid string

	// Lines are the settings and their sources, for `aigw check-config`. Secrets are masked.
	Lines []Line
}

// Line is one effective setting and where it came from.
type Line struct {
	Key, Value, Source string
}

// Resolve works out the telemetry settings from the config and the environment.
func Resolve(cfg *config.Config, env config.Env) (*Settings, error) {
	r := &resolver{cfg: cfg, env: env, s: &Settings{}}
	if err := r.resolve(); err != nil {
		return nil, err
	}
	return r.s, nil
}

type resolver struct {
	cfg *config.Config
	env config.Env
	s   *Settings
}

func (r *resolver) getenv(names ...string) (string, string) {
	for _, n := range names {
		if v := strings.TrimSpace(r.env.Getenv(n)); v != "" {
			return v, n
		}
	}
	return "", ""
}

func (r *resolver) line(key, value, source string) {
	r.s.Lines = append(r.s.Lines, Line{Key: key, Value: value, Source: source})
}

func (r *resolver) resolve() error {
	t := r.cfg.Telemetry
	disabled, _ := r.getenv("OTEL_SDK_DISABLED")
	sdkOff := strings.EqualFold(disabled, "true")

	var errs []error
	traces, err := r.endpoint("traces", TracesPath, t.Traces.OTLP)
	errs = append(errs, err)
	logs, err := r.endpoint("logs", LogsPath, t.Logs.OTLP)
	errs = append(errs, err)
	r.s.Traces, r.s.Logs = traces, logs

	// Traces are on when the config says so; else per OTEL_TRACES_EXPORTER; else when an endpoint is set.
	switch {
	case t.Traces.Enabled != nil:
		r.s.TracesEnabled = *t.Traces.Enabled
		r.line("telemetry.traces.enabled", strconv.FormatBool(r.s.TracesEnabled), SourceConfig)
	case sdkOff:
		r.line("telemetry.traces.enabled", "false", "env (OTEL_SDK_DISABLED)")
	default:
		v, name := r.getenv("OTEL_TRACES_EXPORTER")
		switch v {
		case "":
			r.s.TracesEnabled = traces.URL != ""
			r.line("telemetry.traces.enabled", strconv.FormatBool(r.s.TracesEnabled), SourceDefault+" (on when an OTLP endpoint is set)")
		case "otlp", "none":
			r.s.TracesEnabled = v == "otlp"
			r.line("telemetry.traces.enabled", strconv.FormatBool(r.s.TracesEnabled), envSource(name))
		default:
			errs = append(errs, fmt.Errorf("OTEL_TRACES_EXPORTER=%s: aigw exports traces only over otlp (or none)", v))
		}
	}
	// Logs are off unless the config or OTEL_LOGS_EXPORTER turns them on.
	switch {
	case t.Logs.Enabled != nil:
		r.s.LogsEnabled = *t.Logs.Enabled
		r.line("telemetry.logs.enabled", strconv.FormatBool(r.s.LogsEnabled), SourceConfig)
	case sdkOff:
		r.line("telemetry.logs.enabled", "false", "env (OTEL_SDK_DISABLED)")
	default:
		v, name := r.getenv("OTEL_LOGS_EXPORTER")
		switch v {
		case "":
			r.line("telemetry.logs.enabled", "false", SourceDefault)
		case "otlp", "none":
			r.s.LogsEnabled = v == "otlp"
			r.line("telemetry.logs.enabled", strconv.FormatBool(r.s.LogsEnabled), envSource(name))
		default:
			errs = append(errs, fmt.Errorf("OTEL_LOGS_EXPORTER=%s: aigw exports logs only over otlp (or none)", v))
		}
	}
	if r.s.TracesEnabled && traces.URL == "" {
		errs = append(errs, errors.New("traces are enabled but no OTLP endpoint is set: set telemetry.otlp.endpoint or OTEL_EXPORTER_OTLP_ENDPOINT"))
	}
	if r.s.LogsEnabled && logs.URL == "" {
		errs = append(errs, errors.New("logs are enabled but no OTLP endpoint is set: set telemetry.otlp.endpoint, telemetry.logs.otlp.endpoint or OTEL_EXPORTER_OTLP_ENDPOINT"))
	}
	r.s.AppLogs = t.Logs.AppLogs
	r.line("telemetry.logs.app_logs", strconv.FormatBool(r.s.AppLogs), sourceOf(t.Logs.AppLogs, false))
	r.line("telemetry.logs.details_events", t.Logs.DetailsEvents, sourceOf(t.Logs.DetailsEvents, config.DetailsContentOnly))

	errs = append(errs, r.sampler(), r.propagators(), r.resource(), r.capture())
	var err1, err2 error
	r.s.TraceBatch, err1 = r.batch("telemetry.traces.batch", "OTEL_BSP_", t.Traces.Batch, Batch{2048, 512, 5 * time.Second, 30 * time.Second})
	r.s.LogBatch, err2 = r.batch("telemetry.logs.batch", "OTEL_BLRP_", t.Logs.Batch, Batch{2048, 512, time.Second, 30 * time.Second})
	errs = append(errs, err1, err2)
	for _, l := range []struct {
		key string
		on  bool
	}{{"telemetry.traces.discovery", t.Traces.Discovery}, {"telemetry.traces.probes", t.Traces.Probes}, {"telemetry.traces.metrics_scrapes", t.Traces.MetricsScrapes}, {"telemetry.traces.ui", t.Traces.UI}} {
		def := l.key == "telemetry.traces.discovery"
		r.line(l.key, strconv.FormatBool(l.on), sourceOf(l.on, def))
	}
	if err := r.checkEvents(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func envSource(name string) string { return SourceEnv + " (" + name + ")" }

// sourceOf names config when v differs from the default, which is as close as a defaulted value gets to knowing
// whether the file set it.
func sourceOf[T comparable](v, def T) string {
	if v == def {
		return SourceDefault
	}
	return SourceConfig
}

// endpoint resolves one signal's connection: its own config block, then the shared one, then its own OTEL_* variables,
// then the shared ones, then the defaults.
func (r *resolver) endpoint(signal, path string, own *config.OTLP) (Endpoint, error) {
	shared := r.cfg.Telemetry.OTLP
	upper := strings.ToUpper(signal)
	key := "telemetry." + signal + ".otlp."
	var e Endpoint
	var errs []error
	pickCfg := func(get func(*config.OTLP) string) (string, string) {
		if own != nil && get(own) != "" {
			return get(own), SourceConfig + " (telemetry." + signal + ".otlp)"
		}
		if get(&shared) != "" {
			return get(&shared), SourceConfig + " (telemetry.otlp)"
		}
		return "", ""
	}

	// The endpoint: a config endpoint is a base URL, to which http/protobuf adds the signal's path; the per-signal
	// OTEL variable is used as it is; the shared one is a base URL.
	protocol, src := pickCfg(func(o *config.OTLP) string { return o.Protocol })
	if protocol == "" {
		if v, name := r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_PROTOCOL", "OTEL_EXPORTER_OTLP_PROTOCOL"); v != "" {
			protocol, src = v, envSource(name)
		} else {
			protocol, src = config.ProtocolHTTP, SourceDefault
		}
	}
	if protocol != config.ProtocolHTTP && protocol != config.ProtocolGRPC {
		errs = append(errs, fmt.Errorf("%s protocol %q: want http/protobuf or grpc", signal, protocol))
	}
	e.Protocol = protocol
	r.line(key+"protocol", protocol, src)

	base, src := pickCfg(func(o *config.OTLP) string { return o.Endpoint })
	switch {
	case base != "":
		e.URL = signalURL(base, path, protocol)
	default:
		if v, name := r.getenv("OTEL_EXPORTER_OTLP_" + upper + "_ENDPOINT"); v != "" {
			e.URL, src = v, envSource(name)
		} else if v, name := r.getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); v != "" {
			e.URL, src = signalURL(v, path, protocol), envSource(name)
		} else {
			src = SourceDefault + " (none)"
		}
	}
	if e.URL != "" {
		u, err := url.Parse(e.URL)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
			errs = append(errs, fmt.Errorf("%s endpoint %q isn't an http or https URL", signal, config.RedactURL(e.URL)))
		case u.User != nil:
			// Credentials in the URL would show wherever the endpoint does: check-config, errors, logs.
			errs = append(errs, fmt.Errorf("%s endpoint %q has credentials in it: send them as headers instead (headers_file, or OTEL_EXPORTER_OTLP_HEADERS)",
				signal, config.RedactURL(e.URL)))
		}
	}
	r.line(key+"endpoint", e.URL, src)

	// Headers: a config file or variable replaces the OTEL ones entirely; the OTEL per-signal ones add to the shared.
	e.Headers = map[string]string{}
	hfile, hsrc := pickCfg(func(o *config.OTLP) string { return o.HeadersFile })
	henv, hesrc := pickCfg(func(o *config.OTLP) string { return o.HeadersEnv })
	switch {
	case hfile != "":
		raw, err := r.env.Secret(hfile, "")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s headers: %w", signal, err))
		}
		h, err := parseHeaderList(raw, true)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s headers in %s: %w", signal, hfile, err))
		}
		e.Headers = h
		r.line(key+"headers", maskedKeys(h), hsrc+" file "+hfile)
	case henv != "":
		raw, err := r.env.Secret("", henv)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s headers: %w", signal, err))
		}
		h, err := parseHeaderList(raw, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s headers in %s: %w", signal, henv, err))
		}
		e.Headers = h
		r.line(key+"headers", maskedKeys(h), hesrc+" env "+henv)
	default:
		var names []string
		for _, n := range []string{"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_" + upper + "_HEADERS"} {
			h, err := parseHeaderList(r.env.Getenv(n), false)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", n, err))
			}
			if len(h) > 0 {
				names = append(names, n)
			}
			for k, v := range h {
				e.Headers[k] = v
			}
		}
		src := SourceDefault + " (none)"
		if len(names) > 0 {
			src = SourceEnv + " (" + strings.Join(names, ", ") + ")"
		}
		r.line(key+"headers", maskedKeys(e.Headers), src)
	}

	// Timeout, in the config as a duration and in OTEL as milliseconds.
	switch {
	case own != nil && own.Timeout != nil:
		e.Timeout, src = own.Timeout.D(), SourceConfig+" (telemetry."+signal+".otlp)"
	case shared.Timeout != nil:
		e.Timeout, src = shared.Timeout.D(), SourceConfig+" (telemetry.otlp)"
	default:
		if v, name := r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_TIMEOUT", "OTEL_EXPORTER_OTLP_TIMEOUT"); v != "" {
			ms, err := strconv.Atoi(v)
			if err != nil || ms <= 0 {
				errs = append(errs, fmt.Errorf("%s=%s isn't a positive number of milliseconds", name, v))
			}
			e.Timeout, src = time.Duration(ms)*time.Millisecond, envSource(name)
		} else {
			e.Timeout, src = 10*time.Second, SourceDefault
		}
	}
	r.line(key+"timeout", e.Timeout.String(), src)

	comp, src := pickCfg(func(o *config.OTLP) string { return o.Compression })
	if comp == "" {
		if v, name := r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_COMPRESSION", "OTEL_EXPORTER_OTLP_COMPRESSION"); v != "" {
			comp, src = v, envSource(name)
		} else {
			comp, src = "none", SourceDefault
		}
	}
	if comp != "gzip" && comp != "none" {
		errs = append(errs, fmt.Errorf("%s compression %q: want gzip or none", signal, comp))
	}
	e.Compression = comp
	r.line(key+"compression", comp, src)

	// TLS: a config block wins as a whole; else the OTEL certificate variables.
	switch {
	case own != nil && own.TLS != nil:
		e.TLS, src = *own.TLS, SourceConfig+" (telemetry."+signal+".otlp)"
	case shared.TLS != nil:
		e.TLS, src = *shared.TLS, SourceConfig+" (telemetry.otlp)"
	default:
		src = SourceDefault
		e.TLS.CAFile, _ = r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_CERTIFICATE", "OTEL_EXPORTER_OTLP_CERTIFICATE")
		e.TLS.CertFile, _ = r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE")
		e.TLS.KeyFile, _ = r.getenv("OTEL_EXPORTER_OTLP_"+upper+"_CLIENT_KEY", "OTEL_EXPORTER_OTLP_CLIENT_KEY")
		if e.TLS != (config.TLS{}) {
			src = SourceEnv
		}
		if (e.TLS.CertFile == "") != (e.TLS.KeyFile == "") {
			errs = append(errs, fmt.Errorf("%s: the OTEL client certificate and key go together", signal))
		}
	}
	r.line(key+"tls", describeTLS(e.TLS), src)
	if e.TLS != (config.TLS{}) && strings.HasPrefix(e.URL, "http://") {
		// TLS settings on a plain-http endpoint would be silently ignored, the headers sent in the clear.
		errs = append(errs, fmt.Errorf("%s: TLS settings apply only to an https endpoint, and %s is http", signal, e.URL))
	}
	return e, errors.Join(errs...)
}

// signalURL adds the signal's path to a base URL for http/protobuf, unless it's there already. gRPC takes the base.
func signalURL(base, path, protocol string) string {
	b := strings.TrimRight(base, "/")
	if protocol != config.ProtocolHTTP || strings.HasSuffix(b, path) {
		return b
	}
	return b + path
}

// parseHeaderList reads k=v pairs, separated by commas (as OTEL_EXPORTER_OTLP_HEADERS has them) or, in a file, by
// lines too. Values are percent-encoded in the OTEL form.
func parseHeaderList(s string, lines bool) (map[string]string, error) {
	out := map[string]string{}
	sep := func(r rune) bool { return r == ',' || (lines && (r == '\n' || r == '\r')) }
	for item := range strings.FieldsFuncSeq(s, sep) {
		item = strings.TrimSpace(item)
		if item == "" || (lines && strings.HasPrefix(item, "#")) {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, errors.New("want key=value pairs separated by commas")
		}
		dv, err := url.PathUnescape(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = dv
	}
	return out, nil
}

func maskedKeys(h map[string]string) string {
	if len(h) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k+"=***")
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

func describeTLS(t config.TLS) string {
	if t == (config.TLS{}) {
		return "(system roots)"
	}
	var parts []string
	for _, p := range []struct{ k, v string }{{"ca_file", t.CAFile}, {"cert_file", t.CertFile}, {"key_file", t.KeyFile}, {"server_name", t.ServerName}} {
		if p.v != "" {
			parts = append(parts, p.k+"="+p.v)
		}
	}
	if t.InsecureSkipVerify {
		parts = append(parts, "insecure_skip_verify=true")
	}
	return strings.Join(parts, " ")
}

func (r *resolver) sampler() error {
	s := r.cfg.Telemetry.Traces.Sampler
	typ, tsrc := s.Type, SourceConfig
	var errs []error
	if typ == "" {
		if v, name := r.getenv("OTEL_TRACES_SAMPLER"); v != "" {
			typ, tsrc = v, envSource(name)
			if !slices.Contains(config.SamplerTypes, typ) {
				errs = append(errs, fmt.Errorf("OTEL_TRACES_SAMPLER=%s: want one of %s", v, strings.Join(config.SamplerTypes, ", ")))
			}
		} else {
			typ, tsrc = "traceidratio", SourceDefault
		}
	}
	ratio, rsrc := 1.0, SourceDefault
	switch {
	case s.Ratio != nil:
		ratio, rsrc = *s.Ratio, SourceConfig
	default:
		if v, name := r.getenv("OTEL_TRACES_SAMPLER_ARG"); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f < 0 || f > 1 {
				errs = append(errs, fmt.Errorf("OTEL_TRACES_SAMPLER_ARG=%s isn't a ratio from 0 to 1", v))
			}
			ratio, rsrc = f, envSource(name)
		}
	}
	r.s.Sampler, r.s.Ratio = typ, ratio
	r.line("telemetry.traces.sampler.type", typ, tsrc)
	r.line("telemetry.traces.sampler.ratio", strconv.FormatFloat(ratio, 'g', -1, 64), rsrc)
	return errors.Join(errs...)
}

// Propagators are the W3C ones by default; OTEL_PROPAGATORS can name them or turn propagation off.
func (r *resolver) propagators() error {
	v, name := r.getenv("OTEL_PROPAGATORS")
	if v == "" {
		r.s.Propagators = []string{"tracecontext", "baggage"}
		r.line("propagators", "tracecontext,baggage", SourceDefault)
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		p = strings.TrimSpace(p)
		switch p {
		case "tracecontext", "baggage":
			out = append(out, p)
		case "none":
			out = nil
		case "":
		default:
			return fmt.Errorf("OTEL_PROPAGATORS=%s: aigw supports tracecontext, baggage and none", v)
		}
		if p == "none" {
			break
		}
	}
	r.s.Propagators = out
	r.line("propagators", strings.Join(out, ","), envSource(name))
	return nil
}

func (r *resolver) resource() error {
	attrs, err := parseHeaderList(r.env.Getenv("OTEL_RESOURCE_ATTRIBUTES"), false)
	if err != nil {
		return fmt.Errorf("OTEL_RESOURCE_ATTRIBUTES: %w", err)
	}
	src := map[string]string{}
	for k := range attrs {
		src[k] = envSource("OTEL_RESOURCE_ATTRIBUTES")
	}
	attrs["service.name"], src["service.name"] = "aigw", SourceDefault
	if v, name := r.getenv("OTEL_SERVICE_NAME"); v != "" {
		attrs["service.name"], src["service.name"] = v, envSource(name)
	}
	for k, v := range r.cfg.Telemetry.Resource {
		attrs[k], src[k] = v, SourceConfig
	}
	r.s.Resource = attrs
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range attrs {
			if !yield(k) {
				return
			}
		}
	}) {
		r.line("telemetry.resource."+k, attrs[k], src[k])
	}
	return nil
}

func (r *resolver) capture() error {
	t := r.cfg.Telemetry
	r.line("telemetry.capture_content_max_bytes", t.CaptureContentMaxBytes.String(), sourceOf(t.CaptureContentMaxBytes, config.ByteSize(64<<10)))
	if t.CaptureContent != "" {
		m, err := config.ParseCaptureMode(t.CaptureContent)
		r.s.CaptureContent = m
		r.line("telemetry.capture_content", string(m), SourceConfig)
		return err
	}
	v, name := r.getenv("OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT")
	if v == "" {
		r.s.CaptureContent = config.NoContent
		r.line("telemetry.capture_content", string(config.NoContent), SourceDefault)
		return nil
	}
	m, parseErr := config.ParseCaptureMode(v)
	if parseErr != nil {
		// The conventions ask for NO_CONTENT when the variable holds something else; aigw warns at startup.
		m, r.s.CaptureContentInvalid = config.NoContent, v
		name += " held " + strconv.Quote(v) + ", not a mode"
	}
	r.s.CaptureContent = m
	r.line("telemetry.capture_content", string(m), envSource(name))
	return nil
}

func (r *resolver) batch(key, prefix string, c config.Batch, def Batch) (Batch, error) {
	var errs []error
	out := def
	intSetting := func(name string, cfg int, target *int, envName string) {
		switch {
		case cfg > 0:
			*target = cfg
			r.line(key+"."+name, strconv.Itoa(cfg), SourceConfig)
		default:
			if v, n := r.getenv(prefix + envName); v != "" {
				i, err := strconv.Atoi(v)
				if err != nil || i <= 0 {
					errs = append(errs, fmt.Errorf("%s=%s isn't a positive number", n, v))
				}
				*target = i
				r.line(key+"."+name, v, envSource(n))
			} else {
				r.line(key+"."+name, strconv.Itoa(*target), SourceDefault)
			}
		}
	}
	durSetting := func(name string, cfg config.Duration, target *time.Duration, envName string) {
		switch {
		case cfg > 0:
			*target = cfg.D()
			r.line(key+"."+name, cfg.String(), SourceConfig)
		default:
			if v, n := r.getenv(prefix + envName); v != "" {
				ms, err := strconv.Atoi(v)
				if err != nil || ms <= 0 {
					errs = append(errs, fmt.Errorf("%s=%s isn't a positive number of milliseconds", n, v))
				}
				*target = time.Duration(ms) * time.Millisecond
				r.line(key+"."+name, target.String(), envSource(n))
			} else {
				r.line(key+"."+name, target.String(), SourceDefault)
			}
		}
	}
	intSetting("max_queue_size", c.MaxQueueSize, &out.MaxQueueSize, "MAX_QUEUE_SIZE")
	intSetting("max_export_batch_size", c.MaxExportBatchSize, &out.MaxExportBatchSize, "MAX_EXPORT_BATCH_SIZE")
	durSetting("schedule_delay", c.ScheduleDelay, &out.ScheduleDelay, "SCHEDULE_DELAY")
	durSetting("export_timeout", c.ExportTimeout, &out.ExportTimeout, "EXPORT_TIMEOUT")
	if out.MaxExportBatchSize > out.MaxQueueSize {
		out.MaxExportBatchSize = out.MaxQueueSize
	}
	return out, errors.Join(errs...)
}

// checkEvents fails when a capture mode sends content to events but nothing exports log records.
func (r *resolver) checkEvents() error {
	if r.s.LogsEnabled {
		return nil
	}
	var where []string
	if r.s.CaptureContent.Events() {
		where = append(where, "telemetry.capture_content")
	}
	for _, b := range r.cfg.Backends {
		if m, err := config.ParseCaptureMode(b.CaptureContent); err == nil && m.Events() {
			where = append(where, "backends["+b.Name+"].capture_content")
		}
	}
	for _, c := range r.cfg.Clients {
		if m, err := config.ParseCaptureMode(c.CaptureContent); err == nil && m.Events() {
			where = append(where, "clients["+c.Name+"].capture_content")
		}
	}
	if len(where) == 0 {
		return nil
	}
	return fmt.Errorf("%s sends content to events, which needs log export: set telemetry.logs.enabled: true and an OTLP endpoint", strings.Join(where, ", "))
}
