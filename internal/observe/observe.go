// Package observe is how aigw's core reports what happens: one interface per area, implemented by the Prometheus
// metrics and by recorders in tests. The core packages never import Prometheus.
package observe

import "time"

// All is every interface in this package, as the metrics implement them.
type All interface {
	Auth
	Telemetry
	HTTP
	Requests
	GenAI
	Upstream
	Streams
	Content
	Discovery
	Aliases
	Lifecycle
	UI
	Store
	Clients
	Spending
}

// Spending is told about counting what clients spend. How much of a limit is used isn't an event: the metrics read
// it from the ledger at each scrape, so a reset shows without a call.
type Spending interface {
	// SpendingUncounted is a call of a client with a spending limit whose cost isn't known, for one of UncountedReasons:
	// it counts as nothing against the limit.
	SpendingUncounted(client, reason string)
	// SpendingUnsaved is the number of clients whose spending the last save couldn't write; 0 once one succeeds.
	SpendingUnsaved(clients int)
}

// SpendingRatio is how much of one window's spending limit a client has used, 1 being all of it.
type SpendingRatio struct {
	Client, Window string
	Used           float64
}

// Clients is told about the clients in force, with store.clients: how many by source, and how many of the store's are
// held back.
type Clients interface {
	// ClientsInForce is the number of clients in force from a source, one of ClientSources.
	ClientsInForce(source string, n int)
	// ClientsHeldBack is the number of the store's clients not loaded, for one of HeldBackReasons.
	ClientsHeldBack(reason string, n int)
}

// Auth is told about credential checks.
type Auth interface {
	// AuthAttempt is one credential check: realm api or metrics, scheme bearer, basic or none, and its result.
	AuthAttempt(realm, scheme, result string)
	// AuthCacheLookup is one lookup in the Basic-auth verification cache.
	AuthCacheLookup(hit bool)
	// AuthCacheEntries is the number of entries in the cache now.
	AuthCacheEntries(n int)
	// AuthCacheEviction is an entry dropped from the cache, for one of AuthCacheEvictionReasons.
	AuthCacheEviction(reason string)
	// PasswordCheck is one argon2id check and how long it took.
	PasswordCheck(d time.Duration, result string)
	// PasswordChecksWaiting changes the number of checks queued behind the concurrency bound.
	PasswordChecksWaiting(delta int)
	// PasswordCheckWait is how long one check waited in that queue.
	PasswordCheckWait(d time.Duration)
}

// Telemetry is told about aigw's own telemetry pipeline.
type Telemetry interface {
	// TraceSampled is a sampler decision on a span that starts or joins a trace (no parent, or a remote one): decision
	// record or drop, parent none, sampled or not_sampled.
	TraceSampled(decision, parent string)
	// TelemetryExport is one OTLP export call: signal traces or logs, outcome ok or error.
	TelemetryExport(signal, outcome string, items int, d time.Duration)
	// TelemetryDropped is items dropped before export because the queue was full.
	TelemetryDropped(signal string, n int)
	// TelemetryQueue is the number of items waiting for export now.
	TelemetryQueue(signal string, n int)
}

// HTTP is told about every HTTP request aigw serves.
type HTTP interface {
	// HTTPRequest is one finished request: its method, route pattern, status, duration and body sizes.
	HTTPRequest(method, route string, status int, d time.Duration, requestBytes, responseBytes int64)
	// HTTPActive changes the number of requests being served on a route.
	HTTPActive(route string, delta int)
	// CORS is a cross-origin decision: kind preflight or request, result allowed or denied.
	CORS(kind, result string)
}

// Requests is told about routed requests and refusals. alias is the alias the request named, or "" for a direct name
// (or one not yet known).
type Requests interface {
	// RequestRejected is a request refused before reaching a backend.
	RequestRejected(client, api, reason, alias string)
	// AuthSuperseded is an API request refused after its credential checked out, because an admin deleted or
	// disabled its client while it was checked.
	AuthSuperseded()
	// RequestStarted is a routed request on its way to a backend.
	RequestStarted(client, backend, alias string)
	// RequestFinished is a routed request done, by outcome.
	RequestFinished(client, backend, api, outcome, alias string)
}

// GenAILabels are the labels the GenAI metrics carry. Alias is the alias the request named, or "" for a direct name;
// every other label is the call as the backend saw it, aliased or not.
type GenAILabels struct {
	Operation, Provider, Model, ServerAddress, Client, Backend, API, Alias string
}

// Usage is a call's token usage, normalised to the GenAI conventions: input includes cached tokens, output includes
// reasoning tokens.
type Usage struct {
	Input, Output, CacheRead, CacheWrite, Reasoning int64
}

// Inference is one finished GenAI call.
type Inference struct {
	Labels    GenAILabels
	ErrorType string
	Duration  time.Duration
	// TimeToFirstChunk is set for streams that produced content.
	TimeToFirstChunk time.Duration
	// Usage is nil when the backend reported none.
	Usage *Usage
}

// GenAI is told about GenAI calls.
type GenAI interface {
	// Inference is a finished chat or responses call; Embeddings is a finished embeddings call.
	Inference(i Inference)
	Embeddings(i Inference)
	// OutputChunkGap is the time from one output chunk to the next.
	OutputChunkGap(l GenAILabels, d time.Duration)
	// Cost is a call's known cost, an amount in currency (an ISO 4217 code), from source local or provider.
	Cost(l GenAILabels, currency, source string, amount float64)
	// CostDecision is how a call's cost was decided, one of CostDecisions.
	CostDecision(backend, model, decision string)
	// CostClamped is a priced call whose token counts didn't add up, so a token class was priced at 0.
	CostClamped(backend string)
}

// Upstream is told about calls to backends.
type Upstream interface {
	// HTTPClientRequest is one HTTP request to a backend: an inference attempt or a discovery poll.
	HTTPClientRequest(backend, serverAddress string, status int, errorType string, d time.Duration)
	// UpstreamAttempt is one attempt at a backend call, by outcome.
	UpstreamAttempt(backend, outcome string)
	// UpstreamRetry is a retry about to happen: what failed, and the wait before it.
	UpstreamRetry(backend, reason string, wait time.Duration)
	// UpstreamRetriesExhausted is a call that still failed after the last retry.
	UpstreamRetriesExhausted(backend string)
	// UpstreamConnection is a connection an attempt used, new or from the pool.
	UpstreamConnection(backend string, reused bool)
	// UpstreamConnectPhase is one phase of setting up a new connection: dns, connect or tls.
	UpstreamConnectPhase(backend, phase string, d time.Duration)
}

// Streams is told about streamed responses.
type Streams interface {
	StreamActive(backend string, delta int)
	StreamEvent(backend, api string)
	StreamUsageInjected(backend string)
	StreamUsageDropped(backend string)
	StreamUsageMissing(backend string)
}

// Content is told about content capture and GenAI events.
type Content interface {
	// ContentCaptured is a call's content recorded on a signal (span or event), and its size.
	ContentCaptured(signal string, bytes int)
	// ContentTruncated is a content attribute cut at the size cap.
	ContentTruncated(signal string)
	// GenAIEvent is a GenAI event emitted: operation_details or exception.
	GenAIEvent(event string)
}

// Discovery is told about discovery polls and the backends' state.
type Discovery interface {
	DiscoveryPoll(backend, outcome string, d time.Duration)
	DiscoveryModelChange(backend, change string, n int)
	// BackendState is a backend's state after a poll, or at startup for a static list.
	BackendState(backend string, ready, up bool, models int, lastSuccess time.Time)
	// ModelPriced is a model a poll added that a configured price applies to.
	ModelPriced(backend, model string)
}

// Aliases is told about aliases' targets.
type Aliases interface {
	// AliasTarget is whether a request naming an alias would route now: its backend is ready and lists the target, or
	// forwards models it doesn't list.
	AliasTarget(alias, backend string, available bool)
}

// Lifecycle is told about readiness and shutdown.
type Lifecycle interface {
	Ready(ready bool)
	ShuttingDown(on bool)
	ShutdownCut(n int)
}

// UI is told about the web UI's own work.
type UI interface {
	// UISessions is the number of UI sessions now.
	UISessions(n int)
	// UISessionEnded is a session ended, for one of UISessionEndReasons.
	UISessionEnded(reason string)
	// UIRefused is a UI request refused before its handler, for one of UIRefusals.
	UIRefused(reason string)
	// UIStreams changes the number of the UI's streams open.
	UIStreams(delta int)
	// UIStreamRefused is a stream refused, for one of UIStreamRefusals.
	UIStreamRefused(reason string)
	// UIStreamEnded is a stream ended, for one of UIStreamEndReasons.
	UIStreamEnded(reason string)
	// UIStreamEvent is one event written to one stream, one of UIEvents, and its size.
	UIStreamEvent(event string, bytes int)
	// UIFrame is the time the live view took to build and encode one frame of changes.
	UIFrame(d time.Duration)
	// UIRecentRequests is the number of finished requests the live view keeps.
	UIRecentRequests(n int)
	// UIPersistPending is the number of finished requests waiting for the next save of the kept view.
	UIPersistPending(n int)
	// UIPersistDropped is finished requests dropped unsaved because saves kept failing.
	UIPersistDropped(n int)
	// UIPersistSaved is a save of the kept view that succeeded, and when.
	UIPersistSaved(at time.Time)
	// UIRestored is what startup brought back of the kept view and sessions, or dropped: kind one of UIRestoreKinds,
	// result one of UIRestoreResults.
	UIRestored(kind, result string, n int)
	// UIAction is an admin action in the web UI, one of UIActions, and how it went, one of UIActionResults.
	UIAction(action, result string)
}

// Store is told about the store, when aigw has one.
type Store interface {
	// StoreOpened is the store opened: its driver and schema version.
	StoreOpened(driver string, schemaVersion int)
	// StoreOperation is one store operation, one of StoreOperations, by outcome, one of StoreOutcomes.
	StoreOperation(op, outcome string, d time.Duration)
	// StoreState is the store going up or down: since when, and while down, why.
	StoreState(s StoreState)
	// StorePinged is a successful ping, and the store's size it found; size is negative when the provider can't tell.
	StorePinged(at time.Time, size int64)
	// StoreRefused is a request refused because the store was down, from one of StoreSurfaces.
	StoreRefused(surface string)
}

// StoreState is the store's health: up or down since a time, and while down, the error.
type StoreState struct {
	Up    bool
	Since time.Time
	// Err says why the store is down; "" while it's up.
	Err string
}

// Calls is told about each inference request, from the moment it passed authentication to its end, for the web UI's
// live view. The gateway keeps the Call it gets for the request's life.
type Calls interface {
	CallStarted(s CallStart) Call
}

// CallStart is a request that passed authentication.
type CallStart struct {
	// Arrived is when the request arrived, before authentication.
	Arrived                                        time.Time
	API, Client, ClientAddress, UserAgent, TraceID string
}

// CallRoute is what a request named and what that resolved to, as far as it did.
type CallRoute struct {
	// Model is the model as the client named it; Stream whether it asked for a stream.
	Model  string
	Stream bool
	// Alias, Backend and BackendModel are what the name resolved to; "" where it didn't.
	Alias, Backend, BackendModel string
	// ModelLabel is the backend's model as the metrics label it: names a backend forwards without listing them share
	// OtherModel, so it's bounded.
	ModelLabel string
}

// OtherModel is the model label of names a backend forwards without listing them.
const OtherModel = "other"

// CallCost is a call's known cost.
type CallCost struct {
	Amount           float64
	Currency, Source string
}

// CallEnd is how a call that reached a backend ended.
type CallEnd struct {
	Labels             GenAILabels
	Outcome, ErrorType string
	Status, Attempts   int
	Duration           time.Duration
	TimeToFirstChunk   time.Duration
	// Usage is nil when the backend reported none; Cost nil when the cost isn't known, CostMissing then saying why.
	Usage         *Usage
	Cost          *CallCost
	CostMissing   string
	FinishReasons []string
	ResponseModel string
}

// Call is told about one request's steps. Every method is cheap; Chunk, on the stream's path, is an atomic add.
type Call interface {
	// Routed is what the request named and resolved to.
	Routed(r CallRoute)
	// Rejected is the request refused before reaching a backend, for one of RejectionReasons; it ends the call.
	Rejected(reason string, status int)
	// Attempt is attempt n (from 1) at the backend starting.
	Attempt(n int)
	// Retrying is a wait before the next attempt, after what failed.
	Retrying(reason string, wait time.Duration)
	// Responding is the backend's answer arriving: the stream or body is on its way.
	Responding(status int)
	// Chunk is one output chunk relayed.
	Chunk()
	// Usage is the call's usage, as soon as it's known.
	Usage(u Usage)
	// Finished ends a call that reached a backend.
	Finished(e CallEnd)
}

// NopCalls tracks nothing.
type NopCalls struct{}

// CallStarted returns a Call that records nothing.
func (NopCalls) CallStarted(CallStart) Call { return NopCall{} }

// NopCall records nothing.
type NopCall struct{}

func (NopCall) Routed(CallRoute)               {}
func (NopCall) Rejected(string, int)           {}
func (NopCall) Attempt(int)                    {}
func (NopCall) Retrying(string, time.Duration) {}
func (NopCall) Responding(int)                 {}
func (NopCall) Chunk()                         {}
func (NopCall) Usage(Usage)                    {}
func (NopCall) Finished(CallEnd)               {}

// Nop implements every interface in this package and records nothing.
type Nop struct{}

func (Nop) AuthAttempt(string, string, string)  {}
func (Nop) AuthCacheLookup(bool)                {}
func (Nop) AuthCacheEntries(int)                {}
func (Nop) AuthCacheEviction(string)            {}
func (Nop) PasswordCheck(time.Duration, string) {}
func (Nop) PasswordChecksWaiting(int)           {}
func (Nop) PasswordCheckWait(time.Duration)     {}

func (Nop) TraceSampled(string, string)                        {}
func (Nop) TelemetryExport(string, string, int, time.Duration) {}
func (Nop) TelemetryDropped(string, int)                       {}
func (Nop) TelemetryQueue(string, int)                         {}

func (Nop) HTTPRequest(string, string, int, time.Duration, int64, int64) {}
func (Nop) HTTPActive(string, int)                                       {}
func (Nop) CORS(string, string)                                          {}

func (Nop) RequestRejected(string, string, string, string)         {}
func (Nop) AuthSuperseded()                                        {}
func (Nop) RequestStarted(string, string, string)                  {}
func (Nop) RequestFinished(string, string, string, string, string) {}

func (Nop) Inference(Inference)                       {}
func (Nop) Embeddings(Inference)                      {}
func (Nop) OutputChunkGap(GenAILabels, time.Duration) {}
func (Nop) Cost(GenAILabels, string, string, float64) {}
func (Nop) CostDecision(string, string, string)       {}
func (Nop) CostClamped(string)                        {}

func (Nop) HTTPClientRequest(string, string, int, string, time.Duration) {}
func (Nop) UpstreamAttempt(string, string)                               {}
func (Nop) UpstreamRetry(string, string, time.Duration)                  {}
func (Nop) UpstreamRetriesExhausted(string)                              {}
func (Nop) UpstreamConnection(string, bool)                              {}
func (Nop) UpstreamConnectPhase(string, string, time.Duration)           {}

func (Nop) StreamActive(string, int)   {}
func (Nop) StreamEvent(string, string) {}
func (Nop) StreamUsageInjected(string) {}
func (Nop) StreamUsageDropped(string)  {}
func (Nop) StreamUsageMissing(string)  {}

func (Nop) ContentCaptured(string, int) {}
func (Nop) ContentTruncated(string)     {}
func (Nop) GenAIEvent(string)           {}

func (Nop) DiscoveryPoll(string, string, time.Duration)     {}
func (Nop) DiscoveryModelChange(string, string, int)        {}
func (Nop) BackendState(string, bool, bool, int, time.Time) {}
func (Nop) ModelPriced(string, string)                      {}

func (Nop) AliasTarget(string, string, bool) {}

func (Nop) Ready(bool)        {}
func (Nop) ShuttingDown(bool) {}
func (Nop) ShutdownCut(int)   {}

func (Nop) UISessions(int)                 {}
func (Nop) UISessionEnded(string)          {}
func (Nop) UIRefused(string)               {}
func (Nop) UIStreams(int)                  {}
func (Nop) UIStreamRefused(string)         {}
func (Nop) UIStreamEnded(string)           {}
func (Nop) UIStreamEvent(string, int)      {}
func (Nop) UIFrame(time.Duration)          {}
func (Nop) UIRecentRequests(int)           {}
func (Nop) UIPersistPending(int)           {}
func (Nop) UIPersistDropped(int)           {}
func (Nop) UIPersistSaved(time.Time)       {}
func (Nop) UIRestored(string, string, int) {}
func (Nop) UIAction(string, string)        {}

func (Nop) ClientsInForce(string, int)  {}
func (Nop) ClientsHeldBack(string, int) {}

func (Nop) SpendingUncounted(string, string) {}
func (Nop) SpendingUnsaved(int)              {}

func (Nop) StoreOpened(string, int)                      {}
func (Nop) StoreOperation(string, string, time.Duration) {}
func (Nop) StoreState(StoreState)                        {}
func (Nop) StorePinged(time.Time, int64)                 {}
func (Nop) StoreRefused(string)                          {}

var _ All = Nop{}

// The fixed sets of label values. Metrics create every series from them at startup, and the docs list them.
var (
	// RequestOutcomes are how a routed request ends.
	RequestOutcomes = []string{"ok", "backend_error", "upstream_unreachable", "timeout", "stream_idle_timeout", "retries_exhausted", "cancelled", "shutdown"}
	// RejectionReasons are why a request was refused before reaching a backend.
	RejectionReasons = []string{"bad_request", "unsupported_media_type", "body_too_large", "bad_model", "unknown_backend", "backend_not_allowed", "backend_unavailable", "unknown_model", "model_not_allowed", "unsupported_endpoint", "no_translator", "spending_limit", "spending_currency"}
	// AttemptOutcomes are how one attempt at a backend call ends.
	AttemptOutcomes = []string{"ok", "connect_error", "connection_lost", "timeout", "status_429", "status_4xx", "status_500", "status_502", "status_503", "status_504", "status_5xx", "cancelled", "response_too_large", "bad_response"}
	// RetryReasons are what failed before a retry.
	RetryReasons = []string{"connect", "connection_lost", "status_429", "status_502", "status_503", "status_504", "status_other"}
	// PollOutcomes are how a discovery poll ends.
	PollOutcomes = []string{"ok", "connect_error", "timeout", "bad_status", "bad_body"}
	// Signals are the telemetry signals.
	Signals = []string{"traces", "logs"}
	// ContentSignals are where captured content goes.
	ContentSignals = []string{"span", "event"}
	// GenAIEvents are the GenAI events aigw emits.
	GenAIEvents = []string{"operation_details", "exception"}
	// CostDecisions are how a call's cost is decided: a configured price, one replacing the backend's own cost, the
	// backend's cost, or unknown for want of a price, of usage, or of a valid reported cost, or because the call failed
	// first.
	CostDecisions = []string{"local", "local_over_provider", "provider", "no_price", "no_usage", "bad_provider_cost", "call_failed"}
	// UncountedReasons are why a call's cost isn't known, so it counts as nothing against a spending limit: the
	// CostDecisions that say so.
	UncountedReasons = []string{"no_price", "no_usage", "bad_provider_cost", "call_failed"}
	// SpendingWindows are the windows a spending limit may be set for.
	SpendingWindows = []string{"daily", "weekly", "monthly"}
	// CostSources are where a known cost came from.
	CostSources = []string{"local", "provider"}
	// RelaxedSettings are the security relaxations aigw reports.
	RelaxedSettings = []string{"metrics_auth_none", "anonymous_access", "insecure_skip_verify", "otlp_insecure_skip_verify", "content_capture", "trace_logging", "ui_auth_none", "ui_insecure_cookie"}
	// UISessionEndReasons are why a UI session ended: logged out, idle too long, past its lifetime, or evicted as the
	// oldest when the cap was reached.
	UISessionEndReasons = []string{"logout", "idle", "lifetime", "capacity"}
	// UIRefusals are why a UI request was refused before its handler: a host name not aigw's (without auth), a write
	// from another site, a body that isn't JSON, or no valid session or credential.
	UIRefusals = []string{"unknown_host", "cross_site", "not_json", "unauthenticated"}
	// UIStreamRefusals are why a UI stream was refused: ui.stream.max_streams were open.
	UIStreamRefusals = []string{"limit"}
	// UIStreamEndReasons are how a UI stream ended: the page went, it fell behind, its session ended, aigw shut down,
	// or a write to it didn't complete within server.write_timeout.
	UIStreamEndReasons = []string{"client_gone", "slow", "session_ended", "shutdown", "write_timeout"}
	// ClientSources are where a client in force comes from: the config file, or the store.
	ClientSources = []string{"file", "store"}
	// HeldBackReasons are why a client in the store isn't loaded: the file defines a client of that name (the file's
	// wins), or it no longer passes validation against the file.
	HeldBackReasons = []string{"file_defines", "invalid"}
	// UIActions are the web UI's admin actions.
	UIActions = []string{"client_create", "client_update", "client_delete", "token_add", "token_revoke", "basic_set", "basic_remove", "client_export", "credential_generate", "models_preview", "live_reset"}
	// UIActionResults are how an admin action went: done, refused as invalid, conflicting with a change made since
	// (or a name taken), not allowed for the user's role, about something that doesn't exist, or failed in the store.
	UIActionResults = []string{"ok", "invalid", "conflict", "forbidden", "not_found", "store_error"}
	// AuthCacheEvictionReasons are why a cached password check was dropped: it expired, the cache was full, or its
	// client's credentials changed (or it was disabled or deleted) in the web UI.
	AuthCacheEvictionReasons = []string{"expired", "capacity", "changed"}
	// UIRestoreKinds are what startup brings back of the kept view, and the kept sessions.
	UIRestoreKinds = []string{"requests", "groups", "slots", "sessions"}
	// UIRestoreResults are whether something kept was brought back, or dropped (removed from the config, unreadable,
	// too old, or kept at another resolution; a session expired, or its user removed or changed).
	UIRestoreResults = []string{"restored", "dropped"}
	// UIEvents are the events a UI stream sends.
	UIEvents = []string{"snapshot", "requests", "stats", "backends", "aliases", "server", "clients", "ping", "bye"}
	// StoreOperations are the store's operations: opening it, applying migrations, the copy taken before migrating,
	// the health check, loading, saving and resetting the web UI's kept live view, saving, loading and clearing its
	// kept sessions, and the clients made in the web UI: loading them and their revision, creating, updating and
	// deleting one, and recording, reading and pruning the audit; and loading, saving and clearing what clients spent.
	StoreOperations = []string{
		"open", "migrate", "backup", "ping", "live_load", "live_save", "live_reset", "sessions_save", "sessions_load",
		"sessions_clear", "clients_load", "clients_revision", "client_create", "client_update", "client_delete",
		"audit_record", "audit_read", "audit_prune", "spending_load", "spending_save", "spending_clear",
	}
	// StoreOutcomes are how a store operation ends: done, failed, out of time, refused as conflicting with what the
	// store holds, about something the store doesn't hold, or refused because another aigw holds the store.
	StoreOutcomes = []string{"ok", "error", "timeout", "conflict", "not_found", "locked"}
	// StoreSurfaces are where requests are refused while the store is down: the API, /metrics, a web UI action that
	// needs the store, and anything else (unknown paths, the root).
	StoreSurfaces = []string{"api", "metrics", "ui_action", "other"}
)
