package live

import (
	"encoding/json"
	"time"

	"github.com/Scrin/aigw/internal/config"
)

// The wire types: what the stream's events carry, as JSON. Times are RFC 3339; durations are seconds. A change here
// changes the golden files (go test ./internal/live -update), web/src/api/types.ts and the views that show it.

// RequestView is one request as the UI shows it.
type RequestView struct {
	// ID is the request's number since aigw started; with the epoch it's unique.
	ID            string    `json:"id"`
	Arrived       time.Time `json:"arrived"`
	API           string    `json:"api"`
	Client        string    `json:"client"`
	ClientAddress string    `json:"client_address"`
	UserAgent     string    `json:"user_agent,omitempty"`
	// Model is the model as the client named it; Alias, Backend and BackendModel what it resolved to.
	Model        string `json:"model,omitempty"`
	Alias        string `json:"alias,omitempty"`
	Backend      string `json:"backend,omitempty"`
	BackendModel string `json:"backend_model,omitempty"`
	Stream       bool   `json:"stream"`
	// Phase is routing, upstream (waiting for the backend's answer), retry_wait, streaming, receiving (a body that
	// isn't streamed), done or rejected.
	Phase      string     `json:"phase"`
	Attempts   int        `json:"attempts"`
	Retries    []Retry    `json:"retries,omitempty"`
	RetryUntil *time.Time `json:"retry_until,omitempty"`
	Status     int        `json:"status,omitempty"`
	// Outcome is how a routed request ended (aigw_requests_total's outcome), or why it was refused (a rejection reason).
	Outcome   string `json:"outcome,omitempty"`
	ErrorType string `json:"error_type,omitempty"`
	Chunks    int64  `json:"chunks"`
	// FirstChunk is when the first output chunk was relayed; TTFC the time to it from the call's start, at its end.
	FirstChunk    *time.Time `json:"first_chunk,omitempty"`
	TTFC          float64    `json:"ttfc,omitempty"`
	Duration      float64    `json:"duration,omitempty"`
	Usage         *Tokens    `json:"usage,omitempty"`
	Cost          *Cost      `json:"cost,omitempty"`
	CostMissing   string     `json:"cost_missing,omitempty"`
	FinishReasons []string   `json:"finish_reasons,omitempty"`
	ResponseModel string     `json:"response_model,omitempty"`
	TraceID       string     `json:"trace_id,omitempty"`
	Ended         *time.Time `json:"ended,omitempty"`
}

// Retry is one wait between attempts: what failed, and how long aigw waited.
type Retry struct {
	Reason string  `json:"reason"`
	Wait   float64 `json:"wait"`
}

// Tokens are a token count by class, normalised as the GenAI conventions say: input includes cached tokens, output
// includes reasoning tokens.
type Tokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Reasoning  int64 `json:"reasoning"`
}

// Cost is a call's known cost.
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Source   string  `json:"source"`
}

// Progress is an active stream's output so far, sent when only that changed.
type Progress struct {
	ID         string     `json:"id"`
	Chunks     int64      `json:"chunks"`
	FirstChunk *time.Time `json:"first_chunk,omitempty"`
}

// RequestsEvent carries the requests that changed: started or moved on (upsert), streamed more (progress), or ended.
type RequestsEvent struct {
	Seq      uint64        `json:"seq"`
	Now      time.Time     `json:"now"`
	Upsert   []RequestView `json:"upsert"`
	Progress []Progress    `json:"progress"`
	Ended    []RequestView `json:"ended"`
}

// Slot is one slot of the history: what happened in it, and the levels at its end.
type Slot struct {
	At time.Time `json:"at"`
	// Requests are the routed calls that ended in it; Errors those that didn't end ok; Rejected the requests refused.
	Requests int64              `json:"requests"`
	Errors   int64              `json:"errors"`
	Rejected int64              `json:"rejected"`
	Input    int64              `json:"input"`
	Output   int64              `json:"output"`
	Chunks   int64              `json:"chunks"`
	Cost     map[string]float64 `json:"cost,omitempty"`
	Active   int                `json:"active"`
	Streams  int                `json:"streams"`
}

// Rates are per second.
type Rates struct {
	Requests float64 `json:"requests"`
	Errors   float64 `json:"errors"`
	Rejected float64 `json:"rejected"`
	Input    float64 `json:"input"`
	Output   float64 `json:"output"`
	Chunks   float64 `json:"chunks"`
}

// RateWindows are rates over the last 10 seconds, minute and five minutes (or the history window, if shorter).
type RateWindows struct {
	S10 Rates `json:"10s"`
	M1  Rates `json:"1m"`
	M5  Rates `json:"5m"`
}

// Percentiles are p50, p95 and p99, in seconds, over the finished requests the live view keeps, and how many there
// were.
type Percentiles struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

// Latency is the duration and time to first chunk of the calls that ended in the last minute and five minutes.
type Latency struct {
	Duration1m Percentiles `json:"duration_1m"`
	Duration5m Percentiles `json:"duration_5m"`
	TTFC1m     Percentiles `json:"ttfc_1m"`
	TTFC5m     Percentiles `json:"ttfc_5m"`
}

// Totals are counts since aigw started.
type Totals struct {
	// Requests are the routed calls that ended, by outcome in Outcomes; Rejected the requests refused, by reason.
	Requests int64              `json:"requests"`
	Outcomes map[string]int64   `json:"outcomes"`
	Rejected map[string]int64   `json:"rejected"`
	Tokens   Tokens             `json:"tokens"`
	Cost     map[string]float64 `json:"cost"`
	Chunks   int64              `json:"chunks"`
	// DurationSum and TTFCSum (over TTFCCount streams) are for means.
	DurationSum float64 `json:"duration_sum"`
	TTFCSum     float64 `json:"ttfc_sum"`
	TTFCCount   int64   `json:"ttfc_count"`
	// Attempts by outcome and Retries by reason are a backend's.
	Attempts map[string]int64 `json:"attempts,omitempty"`
	Retries  map[string]int64 `json:"retries,omitempty"`
	LastSeen *time.Time       `json:"last_seen,omitempty"`
}

// GroupView is the gateway's, a backend's, a client's, a model's or an alias's figures.
type GroupView struct {
	Totals
	Active  int         `json:"active"`
	Streams int         `json:"streams"`
	Rates   RateWindows `json:"rates"`
	// Latency is the gateway's and each backend's.
	Latency *Latency `json:"latency,omitempty"`
	// Spending is how much of each of a client's spending limits is used, the shortest window first.
	Spending []SpendingView `json:"spending,omitempty"`
}

// SpendingView is how much of one window's spending limit a client has used.
type SpendingView struct {
	// Window is daily, weekly or monthly.
	Window string `json:"window"`
	// Used is the part of the limit that's used: 1 is all of it, and more an overshoot.
	Used float64 `json:"used"`
	// Spent is by currency, those the limit has no amount in included: they don't count.
	Spent map[string]float64 `json:"spent"`
	// Uncounted are the calls whose cost isn't known, which count as nothing.
	Uncounted int64 `json:"uncounted"`
	// Began is when this day, week or month began, and Resets when the next one does.
	Began  time.Time `json:"began"`
	Resets time.Time `json:"resets"`
	// CountedSince is when counting began, when that's after Began: spending isn't kept, and aigw started then.
	CountedSince *time.Time `json:"counted_since,omitempty"`
}

// Groups are GroupViews by what they're of: models as <backend>/<model>, with names a backend forwards without listing
// them as <backend>/other. In a stats event only the groups that changed are there.
type Groups struct {
	Global   json.RawMessage            `json:"global,omitempty"`
	Backends map[string]json.RawMessage `json:"backends"`
	Clients  map[string]json.RawMessage `json:"clients"`
	Models   map[string]json.RawMessage `json:"models"`
	Aliases  map[string]json.RawMessage `json:"aliases"`
}

// Internals are aigw's own state.
type Internals struct {
	Auth       map[string]map[string]int64 `json:"auth"`
	AuthCache  int                         `json:"auth_cache"`
	PWWaiting  int                         `json:"password_checks_waiting"`
	Telemetry  map[string]TelemetryView    `json:"telemetry"`
	HTTPActive map[string]int              `json:"http_active"`
	Runtime    RuntimeView                 `json:"runtime"`
	// Store is the store's figures since aigw started, when it has a store.
	Store *StoreStats `json:"store,omitempty"`
}

// StoreView is the store's state: what it is, and whether it's up, since when, and while down, why. While it's down,
// aigw refuses everything but the web UI.
type StoreView struct {
	Driver        string    `json:"driver"`
	SchemaVersion int       `json:"schema_version"`
	Up            bool      `json:"up"`
	Since         time.Time `json:"since"`
	Error         string    `json:"error,omitempty"`
}

// StoreStats are the store's figures since aigw started.
type StoreStats struct {
	// LastPing is when a ping last succeeded; Size the store's size it found, when the provider can tell.
	LastPing *time.Time `json:"last_ping,omitempty"`
	Size     *int64     `json:"size,omitempty"`
	// Operations are counted by operation, then outcome; Refused are the requests refused while it was down, by
	// surface.
	Operations map[string]map[string]int64 `json:"operations"`
	Refused    map[string]int64            `json:"refused"`
	// Live is the kept view's saves (store.live), when it's on.
	Live *LiveSaveView `json:"live,omitempty"`
}

// LiveSaveView is the kept view's saves: the last that succeeded, the finished requests waiting for the next, the
// saves that failed and the requests dropped unsaved since aigw started.
type LiveSaveView struct {
	LastSave    *time.Time `json:"last_save,omitempty"`
	Pending     int        `json:"pending"`
	FailedSaves int64      `json:"failed_saves"`
	Dropped     int64      `json:"dropped"`
}

// RestoredView is what startup brought back of the kept view: how many requests, and when it was last saved before
// this start. The time between that and aigw's start is the downtime the charts leave blank.
type RestoredView struct {
	Requests int       `json:"requests"`
	Until    time.Time `json:"until"`
}

// TelemetryView is one OTLP signal's export.
type TelemetryView struct {
	Queue   int   `json:"queue"`
	Dropped int64 `json:"dropped"`
	OK      int64 `json:"exports_ok"`
	Errors  int64 `json:"exports_failed"`
}

// RuntimeView is Go's runtime.
type RuntimeView struct {
	Goroutines int    `json:"goroutines"`
	HeapBytes  uint64 `json:"heap_bytes"`
	GCCycles   uint64 `json:"gc_cycles"`
}

// StatsEvent is sent once a slot: the slots that ended since the last one (usually one), for the gateway and each
// backend; the groups that changed; and the internals.
type StatsEvent struct {
	Seq       uint64    `json:"seq"`
	Now       time.Time `json:"now"`
	Slots     History   `json:"slots"`
	Groups    Groups    `json:"groups"`
	Internals Internals `json:"internals"`
}

// BackendView is a backend's state.
type BackendView struct {
	Name           string   `json:"name"`
	Ready          bool     `json:"ready"`
	Up             bool     `json:"up"`
	Static         bool     `json:"static"`
	ForwardUnknown bool     `json:"forward_unknown"`
	Models         []string `json:"models"`
	// Include and Exclude are the backend's filter (discovery.include and exclude): the models it serves, a forwarded
	// name included. Left out when empty.
	Include     []string   `json:"include,omitempty"`
	Exclude     []string   `json:"exclude,omitempty"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	LastPoll    *PollView  `json:"last_poll,omitempty"`
}

// PollView is a discovery poll.
type PollView struct {
	At       time.Time `json:"at"`
	Outcome  string    `json:"outcome"`
	Duration float64   `json:"duration"`
}

// AliasView is an alias and whether it routes now.
type AliasView struct {
	Name      string `json:"name"`
	Backend   string `json:"backend"`
	Model     string `json:"model"`
	Available bool   `json:"available"`
}

// ClientView is a client as the config or the store has it.
type ClientView struct {
	Name string `json:"name"`
	// Backends are the backends it may use; null is every one.
	Backends []string `json:"backends"`
	// Models are the models it may use, its include and exclude patterns; null is every model.
	Models *ModelsView `json:"models"`
	// Limits are what bounds its use, in the config file's shape; null is no limit.
	Limits         *config.ClientLimits `json:"limits"`
	CaptureContent string               `json:"capture_content"`
	// Source is file or store (made in the web UI); a store client may be disabled, and held back (file_defines,
	// invalid) when it doesn't fit the file.
	Source      string `json:"source"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description,omitempty"`
	HeldBack    string `json:"held_back,omitempty"`
}

// ModelsView is a client's model restriction: its <backend>/<model> patterns.
type ModelsView struct {
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// ClientsEvent carries every client when an admin changed one.
type ClientsEvent struct {
	Seq     uint64       `json:"seq"`
	Now     time.Time    `json:"now"`
	Clients []ClientView `json:"clients"`
}

// Relaxation is a security relaxation in force.
type Relaxation struct {
	Setting  string   `json:"setting"`
	What     string   `json:"what"`
	Backends []string `json:"backends,omitempty"`
}

// ServerView is aigw itself.
type ServerView struct {
	Version      string       `json:"version"`
	GoVersion    string       `json:"go_version"`
	Started      time.Time    `json:"started"`
	Ready        bool         `json:"ready"`
	ShuttingDown bool         `json:"shutting_down"`
	Readiness    string       `json:"readiness"`
	Relaxations  []Relaxation `json:"relaxations"`
	Costs        bool         `json:"costs"`
	// TraceLink is ui.links.trace: a URL template with {trace_id}, {start_ms} and {end_ms}, or "".
	TraceLink string `json:"trace_link,omitempty"`
	// RecentLimit is ui.recent_requests; Resolution and Window the history's, in seconds.
	RecentLimit int     `json:"recent_limit"`
	Resolution  float64 `json:"resolution"`
	Window      float64 `json:"window"`
	// Store is the store's state, when aigw has one.
	Store *StoreView `json:"store,omitempty"`
	// Since is when the totals began: aigw's start, or with a kept view (Kept), when it began keeping one.
	Since time.Time `json:"since"`
	Kept  bool      `json:"kept"`
	// Restored is what startup brought back of the kept view, if anything.
	Restored *RestoredView `json:"restored,omitempty"`
}

// ServerEvent is sent when readiness, the shutdown or the store's state changes.
type ServerEvent struct {
	Seq          uint64     `json:"seq"`
	Now          time.Time  `json:"now"`
	Ready        bool       `json:"ready"`
	ShuttingDown bool       `json:"shutting_down"`
	Store        *StoreView `json:"store,omitempty"`
}

// BackendsEvent carries the backends whose state changed.
type BackendsEvent struct {
	Seq      uint64        `json:"seq"`
	Now      time.Time     `json:"now"`
	Backends []BackendView `json:"backends"`
}

// AliasesEvent carries the aliases whose availability changed.
type AliasesEvent struct {
	Seq     uint64      `json:"seq"`
	Now     time.Time   `json:"now"`
	Aliases []AliasView `json:"aliases"`
}

// History is the window's slots, oldest first, for the gateway and each backend.
type History struct {
	Global   []Slot            `json:"global"`
	Backends map[string][]Slot `json:"backends"`
}

// Snapshot is the stream's first event: everything, as of Seq.
type Snapshot struct {
	Seq      uint64        `json:"seq"`
	Now      time.Time     `json:"now"`
	Epoch    time.Time     `json:"epoch"`
	Server   ServerView    `json:"server"`
	Clients  []ClientView  `json:"clients"`
	Backends []BackendView `json:"backends"`
	Aliases  []AliasView   `json:"aliases"`
	Active   []RequestView `json:"active"`
	// Recent are the finished requests kept, newest first.
	Recent    []RequestView `json:"recent"`
	Groups    Groups        `json:"groups"`
	History   History       `json:"history"`
	Internals Internals     `json:"internals"`
}
