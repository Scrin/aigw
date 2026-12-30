// Package metrics is aigw's Prometheus metrics: every metric aigw exposes at /metrics, defined in one catalogue that
// the docs are checked against, and the observer methods the core reports through. Series whose labels the config
// bounds are created at zero at startup, so a rate of zero shows as zero and a missing series means something broke.
package metrics

import (
	"net/http"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/version"
)

// Def describes one metric, for the docs-coverage test.
type Def struct {
	Name, Type, Help string
	Labels           []string
}

// Metrics holds every metric.
type Metrics struct {
	reg    *prometheus.Registry
	defs   []Def
	labels config.MetricLabels
	native bool
	// costs is costs.enabled: with it off, no cost series exist.
	costs bool
	durB  []float64
	tokB  []float64

	// GenAI, from the semantic conventions.
	inferenceDuration, ttfc, tpoc       *prometheus.HistogramVec
	usageIn, usageOut, usageCacheRead   *prometheus.CounterVec
	usageCacheWrite, usageReasoning     *prometheus.CounterVec
	opInTokens, opOutTokens             *prometheus.HistogramVec
	embeddingsDuration, embeddingsInTok *prometheus.HistogramVec

	// Costs.
	costTotal, costDecisions, costClamped *prometheus.CounterVec
	opCost                                *prometheus.HistogramVec

	// HTTP, client-facing.
	httpDuration          *prometheus.HistogramVec
	httpActive            *prometheus.GaugeVec
	httpReqSize, httpResp *prometheus.HistogramVec
	cors                  *prometheus.CounterVec

	// Authentication.
	authAttempts     *prometheus.CounterVec
	authCacheLookups *prometheus.CounterVec
	authCacheEntries prometheus.Gauge
	authCacheEvict   *prometheus.CounterVec
	authSuperseded   prometheus.Counter
	pwDuration       *prometheus.HistogramVec
	pwWaiting        prometheus.Gauge
	pwWait           prometheus.Histogram

	// Requests and routing.
	requests   *prometheus.CounterVec
	rejections *prometheus.CounterVec
	inflight   *prometheus.GaugeVec

	// Upstream.
	httpClientDuration *prometheus.HistogramVec
	attempts           *prometheus.CounterVec
	retries            *prometheus.CounterVec
	retriesExhausted   *prometheus.CounterVec
	backoff            *prometheus.HistogramVec
	connections        *prometheus.CounterVec
	connectDuration    *prometheus.HistogramVec

	// Streams.
	streamsActive *prometheus.GaugeVec
	streamEvents  *prometheus.CounterVec
	usageInjected *prometheus.CounterVec
	usageDropped  *prometheus.CounterVec
	usageMissing  *prometheus.CounterVec

	// Content capture and events.
	contentCaptured  *prometheus.CounterVec
	contentBytes     *prometheus.CounterVec
	contentTruncated *prometheus.CounterVec
	genaiEvents      *prometheus.CounterVec

	// Discovery and backends.
	polls         *prometheus.CounterVec
	pollDuration  *prometheus.HistogramVec
	modelChanges  *prometheus.CounterVec
	lastSuccess   *prometheus.GaugeVec
	backendReady  *prometheus.GaugeVec
	backendUp     *prometheus.GaugeVec
	backendModels *prometheus.GaugeVec

	// Telemetry pipeline.
	sampling      *prometheus.CounterVec
	exports       *prometheus.CounterVec
	exportedItems *prometheus.CounterVec
	exportDur     *prometheus.HistogramVec
	dropped       *prometheus.CounterVec
	queue         *prometheus.GaugeVec

	// Aliases.
	aliasAvailable, aliasInfo *prometheus.GaugeVec

	// Logs.
	logLines *prometheus.CounterVec

	// The web UI.
	uiSessions     prometheus.Gauge
	uiSessionEnds  *prometheus.CounterVec
	uiRefused      *prometheus.CounterVec
	uiStreams      prometheus.Gauge
	uiStreamRefuse *prometheus.CounterVec
	uiStreamEnds   *prometheus.CounterVec
	uiStreamEvents *prometheus.CounterVec
	uiStreamBytes  prometheus.Counter
	uiFrame        prometheus.Histogram
	uiRecent       prometheus.Gauge
	uiPending      prometheus.Gauge
	uiDropped      prometheus.Counter
	uiLastSave     prometheus.Gauge
	uiRestored     *prometheus.CounterVec

	// The store.
	storeInfo      *prometheus.GaugeVec
	storeSchema    prometheus.Gauge
	storeSize      prometheus.Gauge
	storeOps       *prometheus.CounterVec
	storeOpDur     *prometheus.HistogramVec
	storeOutages   prometheus.Counter
	storeDown      prometheus.Counter
	storeRefused   *prometheus.CounterVec
	storeMu        sync.Mutex
	storeDownSince time.Time

	// Clients, with store.clients: by source, held back, the admin actions, and the series kept per client.
	clientsGauge *prometheus.GaugeVec
	heldBack     *prometheus.GaugeVec
	uiActions    *prometheus.CounterVec
	clientsMu    sync.Mutex
	bounds       Bounds
	known        map[string][]string

	// Spending limits. spendingRatios reads how much of each is used, at each scrape; nil before SpendingRatios is set.
	spendingUncounted *prometheus.CounterVec
	spendingUnsaved   prometheus.Gauge
	spendingRatios    atomic.Pointer[func() []observe.SpendingRatio]

	// Config, build and lifecycle.
	buildInfo      *prometheus.GaugeVec
	configInfo     *prometheus.GaugeVec
	configLoaded   prometheus.Gauge
	configClients  prometheus.Gauge
	configBackends prometheus.Gauge
	configAliases  prometheus.Gauge
	configPrices   prometheus.Gauge
	relaxed        *prometheus.GaugeVec
	ready          prometheus.Gauge
	shuttingDown   prometheus.Gauge
	shutdownCut    prometheus.Counter
}

// The GenAI metrics' labels.
var (
	genaiLabels    = []string{"gen_ai_operation_name", "gen_ai_provider_name", "gen_ai_request_model", "server_address", "aigw_client", "aigw_backend", "aigw_api", "aigw_alias"}
	genaiErrLabels = append(append([]string{}, genaiLabels...), "error_type")
	costLabels     = append(append([]string{}, genaiLabels...), "currency", "source")
)

// New defines every metric, with the buckets and label switches the config sets.
func New(cfg *config.Config) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(), labels: cfg.Metrics.Labels, native: cfg.Metrics.NativeHistograms, costs: cfg.Costs.Enabled,
		durB: cfg.Metrics.Buckets.Duration, tokB: cfg.Metrics.Buckets.Tokens,
	}
	m.reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	m.inferenceDuration = m.histogram("gen_ai_client_inference_duration_seconds", "GenAI client inference operation duration, from the start of the logical call to its last byte, failed attempts and backoff included (semconv gen_ai.client.inference.duration).", m.durB, genaiErrLabels...)
	m.ttfc = m.histogram("gen_ai_client_inference_time_to_first_chunk_seconds", "Time from the start of a logical inference operation to the first content-bearing chunk of its streaming response (semconv gen_ai.client.inference.time_to_first_chunk).", m.durB, genaiLabels...)
	m.tpoc = m.histogram("gen_ai_client_inference_time_per_output_chunk_seconds", "Time per output chunk after the first, from the end of the previous chunk to the end of this one (semconv gen_ai.client.inference.time_per_output_chunk).", chunkBuckets, genaiLabels...)
	m.usageIn = m.counter("gen_ai_client_inference_usage_input_tokens_total", "Input tokens used, cached ones included (semconv gen_ai.client.inference.usage.input_tokens).", genaiLabels...)
	m.usageOut = m.counter("gen_ai_client_inference_usage_output_tokens_total", "Output tokens used, reasoning ones included (semconv gen_ai.client.inference.usage.output_tokens).", genaiLabels...)
	m.usageCacheRead = m.counter("gen_ai_client_inference_usage_cache_read_input_tokens_total", "Input tokens served from a provider-managed cache (semconv gen_ai.client.inference.usage.cache_read.input_tokens).", genaiLabels...)
	m.usageCacheWrite = m.counter("gen_ai_client_inference_usage_cache_write_input_tokens_total", "Input tokens written to a provider-managed cache (semconv gen_ai.client.inference.usage.cache_write.input_tokens).", genaiLabels...)
	m.usageReasoning = m.counter("gen_ai_client_inference_usage_reasoning_output_tokens_total", "Output tokens used for reasoning (semconv gen_ai.client.inference.usage.reasoning.output_tokens).", genaiLabels...)
	m.opInTokens = m.histogram("gen_ai_client_inference_operation_input_tokens", "Input tokens per inference operation (semconv gen_ai.client.inference.operation.input_tokens).", m.tokB, genaiLabels...)
	m.opOutTokens = m.histogram("gen_ai_client_inference_operation_output_tokens", "Output tokens per inference operation (semconv gen_ai.client.inference.operation.output_tokens).", m.tokB, genaiLabels...)
	m.embeddingsDuration = m.histogram("gen_ai_client_embeddings_duration_seconds", "GenAI client embeddings operation duration (semconv gen_ai.client.embeddings.duration).", m.durB, genaiErrLabels...)
	m.costTotal = m.counter("aigw_cost_total", "Spend, in the currency its currency label names, by everything a GenAI call is labelled with and by where the cost came from (source: local, a configured price; provider, the backend's own).", costLabels...)
	m.opCost = m.histogram("aigw_operation_cost", "Cost per call, in the currency its currency label names (aigw's counterpart of the proposed gen_ai.client.operation.cost).", cfg.Metrics.Buckets.Cost, costLabels...)
	m.costDecisions = m.counter("aigw_cost_decisions_total", "How every call's cost was decided: local, local_over_provider, provider, no_price, no_usage, bad_provider_cost, call_failed.", "aigw_backend", "gen_ai_request_model", "decision")
	m.costClamped = m.counter("aigw_cost_clamped_total", "Priced calls whose token counts didn't add up, so a token class was priced at 0.", "aigw_backend")
	m.embeddingsInTok = m.histogram("gen_ai_client_embeddings_operation_input_tokens", "Input tokens per embeddings operation (semconv gen_ai.client.embeddings.operation.input_tokens).", m.tokB, genaiLabels...)

	m.httpDuration = m.histogram("http_server_request_duration_seconds", "Duration of every HTTP request aigw serves, on every route (semconv http.server.request.duration).", m.durB, "http_request_method", "http_route", "http_response_status_code")
	m.httpActive = m.gauge("http_server_active_requests", "HTTP requests being served (semconv http.server.active_requests).", "http_route")
	m.httpReqSize = m.histogram("http_server_request_body_size_bytes", "Request body sizes (semconv http.server.request.body.size).", sizeBuckets, "http_route")
	m.httpResp = m.histogram("http_server_response_body_size_bytes", "Response body sizes (semconv http.server.response.body.size).", sizeBuckets, "http_route")
	m.cors = m.counter("aigw_cors_requests_total", "Cross-origin decisions, by kind (preflight, request) and result (allowed, denied).", "kind", "result")

	m.authAttempts = m.counter("aigw_auth_attempts_total", "Every credential check, by realm (api, metrics, ui), scheme and result.", "realm", "scheme", "result")
	m.authCacheLookups = m.counter("aigw_auth_cache_lookups_total", "Lookups in the Basic-auth verification cache, by result (hit, miss).", "result")
	m.authCacheEntries = m.gauge1("aigw_auth_cache_entries", "Entries in the Basic-auth verification cache.")
	m.authCacheEvict = m.counter("aigw_auth_cache_evictions_total", "Entries dropped from the Basic-auth verification cache, by reason (expired, capacity, changed).", "reason")
	m.authSuperseded = m.counter1("aigw_auth_superseded_total", "API requests refused after their credential checked out, because an admin deleted or disabled the client while it was checked.")
	m.pwDuration = m.histogram("aigw_password_check_duration_seconds", "argon2id password checks, by result.", pwBuckets, "result")
	m.pwWaiting = m.gauge1("aigw_password_checks_waiting", "Password checks queued behind the concurrency bound.")
	m.pwWait = m.histogram1("aigw_password_check_wait_seconds", "Time password checks spent queued behind the concurrency bound.", pwBuckets)

	m.requests = m.counter("aigw_requests_total", "Every routed request, by client, backend, API, alias and outcome.", "aigw_client", "aigw_backend", "aigw_api", "aigw_alias", "outcome")
	m.rejections = m.counter("aigw_request_rejections_total", "Requests refused before reaching a backend, by client, API, alias and reason.", "aigw_client", "aigw_api", "aigw_alias", "reason")
	m.inflight = m.gauge("aigw_inflight_requests", "Routed requests being served, by client, backend and alias.", "aigw_client", "aigw_backend", "aigw_alias")

	m.httpClientDuration = m.histogram("http_client_request_duration_seconds", "Every HTTP request to a backend, inference attempts and discovery polls (semconv http.client.request.duration).", m.durB, "aigw_backend", "server_address", "http_response_status_code", "error_type")
	m.attempts = m.counter("aigw_upstream_attempts_total", "Every attempt at a backend call, by backend and outcome.", "aigw_backend", "outcome")
	m.retries = m.counter("aigw_upstream_retries_total", "Retries of backend calls, by backend and what failed.", "aigw_backend", "reason")
	m.retriesExhausted = m.counter("aigw_upstream_retries_exhausted_total", "Backend calls that still failed after the last retry.", "aigw_backend")
	m.backoff = m.histogram("aigw_upstream_retry_backoff_seconds", "Waits between attempts at a backend call, Retry-After included.", m.durB, "aigw_backend")
	m.connections = m.counter("aigw_upstream_connections_total", "Connections attempts used, new (reused=false) or from the pool (reused=true).", "aigw_backend", "reused")
	m.connectDuration = m.histogram("aigw_upstream_connect_duration_seconds", "Setting up new connections to a backend, by phase (dns, connect, tls).", pwBuckets, "aigw_backend", "phase")

	m.streamsActive = m.gauge("aigw_streams_active", "Streams being relayed, by backend.", "aigw_backend")
	m.streamEvents = m.counter("aigw_stream_events_total", "SSE events relayed to clients, by backend and API.", "aigw_backend", "aigw_api")
	m.usageInjected = m.counter("aigw_stream_usage_injected_total", "Streams where aigw asked the backend to report usage (include_usage).", "aigw_backend")
	m.usageDropped = m.counter("aigw_stream_usage_dropped_total", "Usage chunks held back from clients that didn't ask for them.", "aigw_backend")
	m.usageMissing = m.counter("aigw_stream_usage_missing_total", "Streams that ended without usage.", "aigw_backend")

	m.contentCaptured = m.counter("aigw_content_captured_total", "Calls whose content was recorded, by signal (span, event).", "signal")
	m.contentBytes = m.counter("aigw_content_bytes_total", "Bytes of content recorded, by signal: what capture costs in storage.", "signal")
	m.contentTruncated = m.counter("aigw_content_truncated_total", "Content attributes cut at the size cap, by signal.", "signal")
	m.genaiEvents = m.counter("aigw_genai_events_total", "GenAI events emitted, by event (operation_details, exception).", "event")

	m.polls = m.counter("aigw_discovery_polls_total", "Every discovery poll, by backend and outcome.", "aigw_backend", "outcome")
	m.pollDuration = m.histogram("aigw_discovery_duration_seconds", "Discovery poll latency, by backend.", m.durB, "aigw_backend")
	m.modelChanges = m.counter("aigw_discovery_model_changes_total", "Models appearing in (added) or leaving (removed) a backend's list.", "aigw_backend", "change")
	m.lastSuccess = m.gauge("aigw_discovery_last_success_timestamp_seconds", "When a backend's last discovery poll succeeded, as a Unix time.", "aigw_backend")
	m.backendReady = m.gauge("aigw_backend_ready", "1 once a backend's first discovery poll succeeded (or it has a static model list); until then its models get 503.", "aigw_backend")
	m.backendUp = m.gauge("aigw_backend_up", "1 if a backend's last discovery poll succeeded.", "aigw_backend")
	m.backendModels = m.gauge("aigw_backend_models", "Models in a backend's filtered list.", "aigw_backend")

	m.aliasAvailable = m.gauge("aigw_alias_target_available", "1 when a request naming an alias would route now: its target's backend is ready and lists the target, or forwards models it doesn't list.", "aigw_alias", "aigw_backend")
	m.aliasInfo = m.gauge("aigw_alias_info", "Where each alias points: its target's backend and model; always 1.", "aigw_alias", "aigw_backend", "gen_ai_request_model")

	m.sampling = m.counter("aigw_trace_sampling_decisions_total", "Sampler decisions on spans that start or join a trace, by decision (record, drop) and parent (none, sampled, not_sampled).", "decision", "parent")
	m.exports = m.counter("aigw_telemetry_exports_total", "OTLP export calls, by signal (traces, logs) and outcome (ok, error).", "signal", "outcome")
	m.exportedItems = m.counter("aigw_telemetry_exported_items_total", "Spans and log records handed to the exporter, by signal.", "signal")
	m.exportDur = m.histogram("aigw_telemetry_export_duration_seconds", "OTLP export latency, by signal.", m.durB, "signal")
	m.dropped = m.counter("aigw_telemetry_dropped_items_total", "Spans and log records dropped before export because the queue was full, by signal.", "signal")
	m.queue = m.gauge("aigw_telemetry_queue_items", "Spans and log records waiting for export, by signal.", "signal")

	m.logLines = m.counter("aigw_log_messages_total", "Log lines written, by level and component.", "level", "component")

	m.uiSessions = m.gauge1("aigw_ui_sessions", "Web UI sessions now.")
	m.uiSessionEnds = m.counter("aigw_ui_session_ends_total", "Web UI sessions ended, by reason (logout, idle, lifetime, capacity).", "reason")
	m.uiRefused = m.counter("aigw_ui_refused_total", "Web UI requests refused before their handler, by reason (unknown_host, cross_site, not_json, unauthenticated).", "reason")
	m.uiStreams = m.gauge1("aigw_ui_streams", "Web UI streams open now: one per open page.")
	m.uiStreamRefuse = m.counter("aigw_ui_streams_refused_total", "Web UI streams refused, by reason (limit: ui.stream.max_streams were open).", "reason")
	m.uiStreamEnds = m.counter("aigw_ui_stream_ends_total", "Web UI streams ended, by reason (client_gone, slow, session_ended, shutdown, write_timeout).", "reason")
	m.uiStreamEvents = m.counter("aigw_ui_stream_events_total", "Events written to web UI streams, all streams together, by event.", "event")
	m.uiStreamBytes = m.counter1("aigw_ui_stream_bytes_total", "Bytes written to web UI streams, all streams together.")
	m.uiFrame = m.histogram1("aigw_ui_frame_duration_seconds", "Building and encoding one frame of the live view's changes, once for every stream.", pwBuckets)
	m.uiRecent = m.gauge1("aigw_ui_recent_requests", "Finished requests the live view keeps (up to ui.recent_requests).")
	m.uiPending = m.gauge1("aigw_ui_persist_pending", "Finished requests waiting for the next save of the kept live view (store.live).")
	m.uiDropped = m.counter1("aigw_ui_persist_dropped_total", "Finished requests dropped unsaved because saves of the kept live view kept failing.")
	m.uiLastSave = m.gauge1("aigw_ui_persist_last_save_timestamp_seconds", "When the last save of the kept live view succeeded, as a Unix time.")
	m.uiRestored = m.counter("aigw_ui_restored_total", "What startup brought back of the kept live view and sessions, by kind (requests, groups, slots, sessions) and result (restored, dropped).", "kind", "result")

	m.clientsGauge = m.gauge("aigw_clients", "Clients in force, by source (file: the config file; store: made in the web UI).", "source")
	m.heldBack = m.gauge("aigw_clients_held_back", "Clients in the store not loaded, by reason (file_defines: the config file defines a client of that name; invalid: no longer valid against the file).", "reason")
	m.uiActions = m.counter("aigw_ui_actions_total", "Admin actions in the web UI, by action and result.", "action", "result")

	m.spendingRatio("aigw_client_spending_ratio", "How much of a client's spending limit is used, by window (daily, weekly, monthly): 1 is all of it. Read at each scrape. No series with metrics.labels.client off.")
	m.spendingUncounted = m.counter("aigw_client_spending_uncounted_total", "Calls of clients with a spending limit whose cost isn't known, so they count as nothing against it, by client and reason (no_price, no_usage, bad_provider_cost, call_failed).", "aigw_client", "reason")
	m.spendingUnsaved = m.gauge1("aigw_spending_unsaved_clients", "Clients whose spending the last save to the store couldn't write; 0 once a save succeeds, and always without store.spending.")

	m.storeInfo = m.gauge("aigw_store_info", "The store aigw keeps state in, by driver; always 1. No series without a store.", "driver")
	m.storeSchema = m.gauge1("aigw_store_schema_version", "The store's schema version.")
	m.storeSize = m.gauge1("aigw_store_size_bytes", "The store's size, as the last successful ping found it, when the provider can tell.")
	m.storeOps = m.counter("aigw_store_operations_total", "Store operations, by operation and outcome.", "operation", "outcome")
	m.storeOpDur = m.histogram("aigw_store_operation_duration_seconds", "How long store operations took, by operation.", pwBuckets, "operation")
	m.storeOutages = m.counter1("aigw_store_outages_total", "Times the store went down while aigw ran: a ping failed, and aigw started refusing requests.")
	m.storeDown = m.counter1("aigw_store_down_seconds_total", "Time the store has been down since aigw started, counted when it comes back: how much service it cost.")
	m.storeRefused = m.counter("aigw_store_refused_total", "Requests refused because the store was down, by surface (api, metrics, ui_action, other).", "surface")

	m.buildInfo = m.gauge("aigw_build_info", "Build metadata; always 1.", "version", "revision", "goversion")
	m.configInfo = m.gauge("aigw_config_info", "The config in force, as a hash of the effective config without secrets; always 1.", "hash")
	m.configLoaded = m.gauge1("aigw_config_load_timestamp_seconds", "When the config was loaded, as a Unix time.")
	m.configClients = m.gauge1("aigw_config_clients", "Clients in the config file (clients made in the web UI are in aigw_clients).")
	m.configBackends = m.gauge1("aigw_config_backends", "Backends configured.")
	m.configAliases = m.gauge1("aigw_config_aliases", "Aliases configured.")
	m.configPrices = m.gauge1("aigw_config_prices", "Price entries configured, across backends.")
	m.relaxed = m.gauge("aigw_config_relaxed_security", "1 for each security relaxation in force, by setting (and backend, for insecure_skip_verify).", "setting", "aigw_backend")
	m.ready = m.gauge1("aigw_ready", "What /readyz answers: 1 ready, 0 not.")
	m.shuttingDown = m.gauge1("aigw_shutting_down", "1 while aigw drains requests at shutdown.")
	m.shutdownCut = m.counter1("aigw_shutdown_cut_requests_total", "Requests still running when the shutdown grace ran out.")

	m.buildInfo.WithLabelValues(version.Version, version.FullRevision(), runtime.Version()).Set(1)
	return m
}

// The fixed buckets: per-chunk gaps, password checks and connection setup, and body sizes.
var (
	chunkBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}
	pwBuckets    = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}
	sizeBuckets  = []float64{256, 1024, 4096, 16384, 65536, 262144, 1 << 20, 4 << 20, 16 << 20, 64 << 20}
)

func (m *Metrics) def(name, typ, help string, labels []string) {
	m.defs = append(m.defs, Def{Name: name, Type: typ, Help: help, Labels: labels})
}

func (m *Metrics) counter(name, help string, labels ...string) *prometheus.CounterVec {
	m.def(name, "counter", help, labels)
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	m.reg.MustRegister(c)
	return c
}

func (m *Metrics) counter1(name, help string) prometheus.Counter {
	m.def(name, "counter", help, nil)
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
	m.reg.MustRegister(c)
	return c
}

func (m *Metrics) gauge(name, help string, labels ...string) *prometheus.GaugeVec {
	m.def(name, "gauge", help, labels)
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
	m.reg.MustRegister(g)
	return g
}

// spendingRatio defines the one metric that's read from its source at each scrape, rather than set as things happen: a
// limit's use falls to 0 when its window begins again, without a call to set it.
func (m *Metrics) spendingRatio(name, help string) {
	labels := []string{"aigw_client", "window"}
	m.def(name, "gauge", help, labels)
	m.reg.MustRegister(&ratioCollector{m: m, desc: prometheus.NewDesc(name, help, labels, nil)})
}

type ratioCollector struct {
	m    *Metrics
	desc *prometheus.Desc
}

func (c *ratioCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

func (c *ratioCollector) Collect(ch chan<- prometheus.Metric) {
	read := c.m.spendingRatios.Load()
	if read == nil || !c.m.labels.Client { // without the client label, one series can't say whose limit it is
		return
	}
	for _, r := range (*read)() {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, r.Used, r.Client, r.Window)
	}
}

// SpendingRatios sets where aigw_client_spending_ratio reads from.
func (m *Metrics) SpendingRatios(read func() []observe.SpendingRatio) { m.spendingRatios.Store(&read) }

func (m *Metrics) gauge1(name, help string) prometheus.Gauge {
	m.def(name, "gauge", help, nil)
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: help})
	m.reg.MustRegister(g)
	return g
}

func (m *Metrics) histOpts(name, help string, buckets []float64) prometheus.HistogramOpts {
	o := prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets}
	if m.native {
		o.NativeHistogramBucketFactor = 1.1
		o.NativeHistogramMaxBucketNumber = 160
		o.NativeHistogramMinResetDuration = time.Hour
	}
	return o
}

func (m *Metrics) histogram(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
	m.def(name, "histogram", help, labels)
	h := prometheus.NewHistogramVec(m.histOpts(name, help, buckets), labels)
	m.reg.MustRegister(h)
	return h
}

func (m *Metrics) histogram1(name, help string, buckets []float64) prometheus.Histogram {
	m.def(name, "histogram", help, nil)
	h := prometheus.NewHistogram(m.histOpts(name, help, buckets))
	m.reg.MustRegister(h)
	return h
}

// Defs returns every metric's definition, by name.
func (m *Metrics) Defs() []Def {
	out := append([]Def(nil), m.defs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Registry is the registry every metric is in.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Handler serves the metrics in the Prometheus and OpenMetrics formats.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

// client returns a client's label value: its name, or "" when metrics.labels.client is off.
func (m *Metrics) client(name string) string {
	if !m.labels.Client {
		return ""
	}
	return name
}

// alias returns an alias's label value on the request metrics: its name, or "" when metrics.labels.alias is off.
func (m *Metrics) alias(name string) string {
	if !m.labels.Alias {
		return ""
	}
	return name
}

// model returns a model's label value: its name, or "" when metrics.labels.model is off.
func (m *Metrics) model(name string) string {
	if !m.labels.Model {
		return ""
	}
	return name
}
