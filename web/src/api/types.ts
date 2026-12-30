// The live view's wire format, as internal/live/views.go writes it. Times are RFC 3339 strings; durations are seconds.
// A change there changes the golden files (go test ./internal/live -update) and this file together.

export interface Tokens {
  input: number
  output: number
  cache_read: number
  cache_write: number
  reasoning: number
}

export interface Cost {
  amount: number
  currency: string
  source: string
}

export interface Retry {
  reason: string
  wait: number
}

/** routing, upstream (waiting for the backend's answer), retry_wait, streaming, receiving, done or rejected. */
export type Phase = 'routing' | 'upstream' | 'retry_wait' | 'streaming' | 'receiving' | 'done' | 'rejected'

export interface RequestView {
  id: string
  arrived: string
  api: string
  client: string
  client_address: string
  user_agent?: string
  model?: string
  alias?: string
  backend?: string
  backend_model?: string
  stream: boolean
  phase: Phase
  attempts: number
  retries?: Retry[]
  retry_until?: string
  status?: number
  /** How a routed request ended, or why it was refused. */
  outcome?: string
  error_type?: string
  chunks: number
  first_chunk?: string
  ttfc?: number
  duration?: number
  usage?: Tokens
  cost?: Cost
  cost_missing?: string
  finish_reasons?: string[]
  response_model?: string
  trace_id?: string
  ended?: string
}

export interface Progress {
  id: string
  chunks: number
  first_chunk?: string
}

export interface RequestsEvent {
  seq: number
  now: string
  upsert: RequestView[]
  progress: Progress[]
  ended: RequestView[]
}

export interface Slot {
  at: string
  requests: number
  errors: number
  rejected: number
  input: number
  output: number
  chunks: number
  cost?: Record<string, number>
  active: number
  streams: number
}

export interface Rates {
  requests: number
  errors: number
  rejected: number
  input: number
  output: number
  chunks: number
}

export interface RateWindows {
  '10s': Rates
  '1m': Rates
  '5m': Rates
}

export interface Percentiles {
  n: number
  p50: number
  p95: number
  p99: number
}

export interface Latency {
  duration_1m: Percentiles
  duration_5m: Percentiles
  ttfc_1m: Percentiles
  ttfc_5m: Percentiles
}

export interface GroupView {
  requests: number
  outcomes: Record<string, number>
  rejected: Record<string, number>
  tokens: Tokens
  cost: Record<string, number>
  chunks: number
  duration_sum: number
  ttfc_sum: number
  ttfc_count: number
  attempts?: Record<string, number>
  retries?: Record<string, number>
  last_seen?: string
  active: number
  streams: number
  rates: RateWindows
  latency?: Latency
  /** How much of each of a client's spending limits is used, the shortest window first. */
  spending?: SpendingView[]
}

/** The windows a spending limit may be set for. */
export type SpendingWindow = 'daily' | 'weekly' | 'monthly'

/** Amounts of money by currency. As a limit, each is all of the same allowance. */
export type Amounts = Record<string, number>

/** What bounds a client's use, as the config file has it. */
export interface ClientLimits {
  spending?: Partial<Record<SpendingWindow, Amounts>>
}

export interface SpendingView {
  window: SpendingWindow
  /** The part of the limit that's used: 1 is all of it, and more an overshoot. */
  used: number
  /** By currency, those the limit has no amount in included: they don't count. */
  spent: Amounts
  /** Calls whose cost isn't known, which count as nothing. */
  uncounted: number
  began: string
  resets: string
  /** When counting began, when that's after the window did: spending isn't kept, and aigw started then. */
  counted_since?: string
}

/** Groups by what they're of; models as <backend>/<model>. In a stats event, only those that changed. */
export interface Groups {
  global?: GroupView
  backends: Record<string, GroupView>
  clients: Record<string, GroupView>
  models: Record<string, GroupView>
  aliases: Record<string, GroupView>
}

export interface TelemetryView {
  queue: number
  dropped: number
  exports_ok: number
  exports_failed: number
}

export interface Internals {
  auth: Record<string, Record<string, number>>
  auth_cache: number
  password_checks_waiting: number
  telemetry: Record<string, TelemetryView>
  http_active: Record<string, number>
  runtime: { goroutines: number; heap_bytes: number; gc_cycles: number }
  /** The store's figures since aigw started, when it has a store. */
  store?: StoreStats
}

/** The store's state: while it's down, aigw refuses everything but the web UI. */
export interface StoreView {
  driver: string
  schema_version: number
  up: boolean
  since: string
  error?: string
}

export interface StoreStats {
  last_ping?: string
  size?: number
  /** By operation, then outcome. */
  operations: Record<string, Record<string, number>>
  /** Requests refused while the store was down, by surface. */
  refused: Record<string, number>
  /** The kept live view's saves (store.live), when it's on. */
  live?: LiveSaveView
}

export interface LiveSaveView {
  last_save?: string
  pending: number
  failed_saves: number
  dropped: number
}

/** What startup brought back of the kept view; from until to aigw's start, aigw was down. */
export interface RestoredView {
  requests: number
  until: string
}

export interface History {
  global: Slot[]
  backends: Record<string, Slot[]>
}

export interface StatsEvent {
  seq: number
  now: string
  slots: History
  groups: Groups
  internals: Internals
}

export interface PollView {
  at: string
  outcome: string
  duration: number
}

export interface BackendView {
  name: string
  ready: boolean
  up: boolean
  static: boolean
  forward_unknown: boolean
  models: string[]
  /** The backend's filter (discovery.include and exclude): the models it serves, a forwarded name included. */
  include?: string[]
  exclude?: string[]
  last_success?: string
  last_poll?: PollView
}

export interface AliasView {
  name: string
  backend: string
  model: string
  available: boolean
}

/** A client's model restriction: <backend>/<model> patterns a model must match one of (any, without include) and
 * none of which it may match. */
export interface ModelsView {
  include?: string[]
  exclude?: string[]
}

export interface ClientView {
  name: string
  /** null: every backend. */
  backends: string[] | null
  /** null: every model. */
  models: ModelsView | null
  /** null: no limit. */
  limits: ClientLimits | null
  capture_content: string
  /** file: the config file; store: made in this UI. */
  source: 'file' | 'store'
  enabled: boolean
  description?: string
  /** Why a store client isn't loaded: the file defines one of its name, or it no longer fits the file. */
  held_back?: 'file_defines' | 'invalid'
}

export interface ClientsEvent {
  seq: number
  now: string
  clients: ClientView[]
}

/** A client as the UI's API shows it to an admin: with credentials' metadata (never a credential or its hash). */
export interface ClientRecord {
  name: string
  source: 'file' | 'store'
  enabled: boolean
  description?: string
  backends: string[] | null
  /** Left out: every model. */
  models?: ModelsView
  max_request_body?: number
  forward_usage?: string
  sees_costs?: boolean
  /** Left out: no limit. */
  limits?: ClientLimits
  capture_content?: string
  held_back?: 'file_defines' | 'invalid'
  why?: string
  revision?: number
  created?: string
  created_by?: string
  updated?: string
  updated_by?: string
  tokens?: TokenRecord[]
  basic_username?: string
}

/** What a draft restriction would leave a client, from the backends' lists as they stand. */
export interface ModelsPreview {
  /** What the client's /v1/models would list. */
  visible: { id: string; alias?: boolean }[]
  backends: { name: string; may_use: boolean; ready: boolean; forwards: boolean; listed: number; allowed: number }[]
  /** Each pattern's matches among the listed models of the backends it names (null while one isn't discovered);
   * inactive for a backend the draft may not use; forwards when a backend it names forwards names it doesn't list. */
  patterns: {
    list: 'include' | 'exclude'
    pattern: string
    matches: number | null
    inactive?: boolean
    forwards?: boolean
  }[]
}

export interface TokenRecord {
  id: string
  label?: string
  created: string
  created_by: string
}

export interface ClientList {
  /** Whether clients can be made here (store.clients). */
  editable: boolean
  admin: boolean
  clients: ClientRecord[]
  /** The currencies the backends bill in, each with its backends, and the time zone days end in, for a spending
   * limit's form; left out without cost tracking. */
  currencies?: Record<string, string[]>
  time_zone?: string
}

export interface AuditEntry {
  id: number
  at: string
  user: string
  via: string
  client_address: string
  action: string
  target: string
  result: string
  detail: {
    fields?: string[]
    credential?: string
    given?: string
    token?: string
    /** A client's limits before and after, when they changed; null is none. */
    limits?: { old: ClientLimits | null; new: ClientLimits | null }
    error?: string
  }
}

export interface Relaxation {
  setting: string
  what: string
  backends?: string[]
}

export interface ServerView {
  version: string
  go_version: string
  started: string
  ready: boolean
  shutting_down: boolean
  readiness: string
  relaxations: Relaxation[]
  costs: boolean
  trace_link?: string
  recent_limit: number
  resolution: number
  window: number
  store?: StoreView
  /** When the totals began: aigw's start, or with a kept view, when it began keeping one. */
  since: string
  kept: boolean
  restored?: RestoredView
}

export interface ServerEvent {
  seq: number
  now: string
  ready: boolean
  shutting_down: boolean
  store?: StoreView
}

export interface BackendsEvent {
  seq: number
  now: string
  backends: BackendView[]
}

export interface AliasesEvent {
  seq: number
  now: string
  aliases: AliasView[]
}

export interface Snapshot {
  seq: number
  now: string
  epoch: string
  server: ServerView
  clients: ClientView[]
  backends: BackendView[]
  aliases: AliasView[]
  active: RequestView[]
  /** Newest first. */
  recent: RequestView[]
  groups: Groups
  history: History
  internals: Internals
}

/** One effective setting, as check-config prints it. */
export interface Setting {
  key: string
  value: string
  source: string
}
