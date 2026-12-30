# Metrics reference

Everything that happens in aigw has a metric at `/metrics`: every unit of work (HTTP requests on every route, routed
calls, upstream attempts, discovery polls, password checks, telemetry exports, config loading, store operations,
admins' actions), every decision
(authentication, routing, restriction, retries, sampling, content capture, truncation, usage chunks), every failure by
a reason from a fixed set, and the level of every bounded resource. Metrics are the complete record; traces and logs
add detail to it ([tracing](tracing.md)).

- **Every series starts at zero.** Series whose labels the config bounds (clients, backends, APIs and the fixed sets
  of outcomes and reasons below) exist from startup, so `rate()` and `increase()` see their first event, and a
  missing series means something is broken.
- **Bounded labels.** Every label value is bounded by the config (clients, backends, aliases; clients made in the web
  UI by `store.clients.max_clients`), by discovery
  (models), or by the code (APIs, outcomes, reasons). `metrics.labels.client`, `metrics.labels.model` and
  `metrics.labels.alias` can leave those labels empty ([configuration](configuration.md#metrics)).
- **Names.** GenAI metrics follow OpenTelemetry's GenAI semantic conventions (v0.1.0) in their Prometheus form, HTTP
  metrics the HTTP conventions; aigw's own are `aigw_*`.
- **Always on, and authenticated.** `/metrics` needs its own credential unless `metrics.auth: none`
  ([configuration](configuration.md#metrics)).

## GenAI

Recorded for the call as the backend saw it. `gen_ai_request_model` is the backend's model name; with
`aigw_backend` it identifies the prefixed model, and names forwarded without being in the backend's list share the
value `other`, except an alias's target, which the config bounds and which keeps its name. A call through an alias
is recorded under its real model like a direct call, with `aigw_alias` added ([aliases](#aliases)). `aigw_api` is the inbound API and endpoint (`openai_chat_completions`, `openai_responses`,
`openai_embeddings`); `gen_ai_provider_name` is the API used for the backend call (`openai`), unless the backend's
`provider` overrides it. Durations and time to first chunk include failed attempts and retry waits.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `gen_ai_client_inference_duration_seconds` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias`, `error_type` | GenAI client inference operation duration, from the start of the logical call to its last byte, failed attempts and backoff included (semconv gen_ai.client.inference.duration). |
| `gen_ai_client_inference_time_to_first_chunk_seconds` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Time from the start of a logical inference operation to the first content-bearing chunk of its streaming response (semconv gen_ai.client.inference.time_to_first_chunk). |
| `gen_ai_client_inference_time_per_output_chunk_seconds` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Time per output chunk after the first, from the end of the previous chunk to the end of this one (semconv gen_ai.client.inference.time_per_output_chunk). |
| `gen_ai_client_inference_usage_input_tokens_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Input tokens used, cached ones included (semconv gen_ai.client.inference.usage.input_tokens). |
| `gen_ai_client_inference_usage_output_tokens_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Output tokens used, reasoning ones included (semconv gen_ai.client.inference.usage.output_tokens). |
| `gen_ai_client_inference_usage_cache_read_input_tokens_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Input tokens served from a provider-managed cache (semconv gen_ai.client.inference.usage.cache_read.input_tokens). |
| `gen_ai_client_inference_usage_cache_write_input_tokens_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Input tokens written to a provider-managed cache (semconv gen_ai.client.inference.usage.cache_write.input_tokens). |
| `gen_ai_client_inference_usage_reasoning_output_tokens_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Output tokens used for reasoning (semconv gen_ai.client.inference.usage.reasoning.output_tokens). |
| `gen_ai_client_inference_operation_input_tokens` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Input tokens per inference operation (semconv gen_ai.client.inference.operation.input_tokens). |
| `gen_ai_client_inference_operation_output_tokens` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Output tokens per inference operation (semconv gen_ai.client.inference.operation.output_tokens). |
| `gen_ai_client_embeddings_duration_seconds` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias`, `error_type` | GenAI client embeddings operation duration (semconv gen_ai.client.embeddings.duration). |
| `gen_ai_client_embeddings_operation_input_tokens` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias` | Input tokens per embeddings operation (semconv gen_ai.client.embeddings.operation.input_tokens). |

Token usage comes from the backend's own report. Input counts include cached tokens and output counts include
reasoning tokens, so the cache and reasoning counters are parts of them, not additions. A stream without a usage
report adds nothing here and counts in `aigw_stream_usage_missing_total`.

What a change means: a rising `…_duration_seconds` or `…_time_to_first_chunk_seconds` with steady token counts points
at the backend (load, a cold model); rising token counts per operation point at clients sending more context.

## HTTP

Every request aigw serves, on every route: the API, probes, `/metrics`, the web UI (its files as `/ui/`, its API by
path, such as `/ui/api/login`), the root (`/`, where a browser is sent to the UI), and unmatched paths
(`http_route="unmatched"`).
`http_request_method` is the request's method when it's one of the standard nine (`GET`, `HEAD`, `POST`, `PUT`,
`PATCH`, `DELETE`, `CONNECT`, `OPTIONS`, `TRACE`), else `_OTHER`, as the HTTP conventions say: any other value would
let a client grow the series without bound. The SERVER span's name and `http.request.method` use the same value.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `http_server_request_duration_seconds` | histogram | `http_request_method`, `http_route`, `http_response_status_code` | Duration of every HTTP request aigw serves, on every route (semconv http.server.request.duration). |
| `http_server_active_requests` | gauge | `http_route` | HTTP requests being served (semconv http.server.active_requests). |
| `http_server_request_body_size_bytes` | histogram | `http_route` | Request body sizes (semconv http.server.request.body.size). |
| `http_server_response_body_size_bytes` | histogram | `http_route` | Response body sizes (semconv http.server.response.body.size). |
| `aigw_cors_requests_total` | counter | `kind`, `result` | Cross-origin decisions: `kind` is `preflight` or `request`, `result` is `allowed` or `denied` (by `server.cors.allowed_origins`). |

## Authentication

`realm` is `api`, `metrics` or `ui` (the web UI's logins and scripts); `scheme` is `bearer`, `basic` or `none`; `result` is `ok`, `missing`, `malformed`,
`unknown` (no such token or user), `wrong_secret`, `unsupported_scheme`, `anonymous` (a request without
credentials served as the anonymous client), `busy` (a password check turned away because
`auth.password_check_queue` checks were already waiting) or `disabled` (a right credential of a client an admin
disabled in the web UI; it gets the same answer as an unknown one). A cache entry is evicted for `expired`,
`capacity`, or `changed` (its client's credentials changed, or it was disabled or deleted, in the web UI). A request
whose credential checked out just as an admin deleted or disabled its client is refused with 401 and counted in
`aigw_auth_superseded_total`: rare, and only around an admin's change.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_auth_attempts_total` | counter | `realm`, `scheme`, `result` | Every credential check, by realm (api, metrics, ui), scheme and result. |
| `aigw_auth_cache_lookups_total` | counter | `result` | Lookups in the Basic-auth verification cache, by result (hit, miss). |
| `aigw_auth_cache_entries` | gauge |  | Entries in the Basic-auth verification cache. |
| `aigw_auth_cache_evictions_total` | counter | `reason` | Entries dropped from the Basic-auth verification cache, by reason (expired, capacity, changed). |
| `aigw_auth_superseded_total` | counter |  | API requests refused after their credential checked out, because an admin deleted or disabled the client while it was checked. |
| `aigw_password_check_duration_seconds` | histogram | `result` | argon2id password checks, by result. |
| `aigw_password_checks_waiting` | gauge |  | Password checks queued behind the concurrency bound. |
| `aigw_password_check_wait_seconds` | histogram |  | Time password checks spent queued behind the concurrency bound. |

What a change means: a burst of `unknown` or `wrong_secret` results is someone guessing credentials (the shipped
alert watches it); `aigw_password_checks_waiting` above zero for long means argon2id checks are the bottleneck:
raise `auth.password_check_concurrency` or `auth.cache.ttl`.

## Requests and routing

`outcome` is how a routed request ended: `ok`, `backend_error` (the backend answered with an error status),
`upstream_unreachable`, `timeout` (the total request timeout), `stream_idle_timeout`, `retries_exhausted`,
`cancelled` (the client went away) or `shutdown` (cut when the shutdown grace ran out).

`reason` is why a request was refused before reaching a backend: `bad_request` (unreadable body, no model),
`unsupported_media_type` (an inference body that isn't `application/json`),
`body_too_large`, `bad_model` (no prefix and no default backend), `unknown_backend`, `backend_not_allowed` (the client
may not use it; the client gets the same 404 as for an unknown backend), `backend_unavailable` (its first discovery
hasn't succeeded), `unknown_model` (the backend doesn't serve it: it doesn't list it, or its filter leaves it out),
`model_not_allowed` (the client's model restriction leaves it out; the client gets the same 404 as for an unknown
model), `unsupported_endpoint` (e.g. stored responses), `no_translator`, `spending_limit` (429: one of the client's
[spending limits](#spending-limits) is used up) or `spending_currency` (403: the backend bills in a currency the limit
has no amount in).

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_requests_total` | counter | `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias`, `outcome` | Every routed request, by client, backend, API, alias and outcome. |
| `aigw_request_rejections_total` | counter | `aigw_client`, `aigw_api`, `aigw_alias`, `reason` | Requests refused before reaching a backend, by client, API, alias and reason. |
| `aigw_inflight_requests` | gauge | `aigw_client`, `aigw_backend`, `aigw_alias` | Routed requests being served, by client, backend and alias. |

## Aliases

A call through an alias ([configuration](configuration.md#aliases)) is recorded exactly as a direct call to its
target: every label keeps the value it would have, so `gen_ai_request_model` and `aigw_backend` name the real model,
and every query that doesn't mention aliases counts aliased calls with their targets. The alias is added, never
substituted:

- **`aigw_alias`** is on every request-scoped metric that carries `aigw_client`: the GenAI metrics,
  `aigw_requests_total`, `aigw_request_rejections_total` and `aigw_inflight_requests`. Its value is the alias's name,
  or empty for a direct call, which Prometheus treats as absent: `{aigw_alias="chat"}` selects one alias,
  `{aigw_alias!=""}` all aliased traffic, `{aigw_alias=""}` all direct traffic. Metrics keyed by backend or route
  (upstream, streams, content, discovery, HTTP) don't get it: an aliased call lands in the same series there.
- A query that doesn't aggregate now shows one series per alias beside the direct one; aggregate `aigw_alias` away
  (`sum by (…)` without it) when you don't need it. Every panel and rule in `deploy/` already does.
- Series start at zero for each alias's real combinations only: its target's backend, the clients that may use its
  target, the backend and the model (the alias is invisible to the others), and the refusals that can follow
  resolving it (`backend_unavailable`, `unknown_model`, `no_translator`, `bad_request`, `spending_limit` and
  `spending_currency`).
- `metrics.labels.alias: false` leaves `aigw_alias` empty on those metrics. The metrics below keep the name either way.

How many tokens did client `legacy-app` use with the model it really got, whatever name it sent?

```promql
sum by (aigw_backend, gen_ai_request_model) (rate(gen_ai_client_inference_usage_output_tokens_total{aigw_client="legacy-app"}[1h]))
```

Add `aigw_alias` to the `by` list to split out the share that came through each alias.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_alias_target_available` | gauge | `aigw_alias`, `aigw_backend` | 1 when a request naming the alias would route now: its target's backend is ready and lists the target, or forwards models it doesn't list and its filter (`discovery.include`/`exclude`) lets the target through; 0 otherwise. It follows the routing decision, not the backend's health (`aigw_backend_up` says that), and keeps the last good list while polls fail, as routing does. A static target is 1 from startup; a discovered one is 0 until its backend's first successful poll. |
| `aigw_alias_info` | gauge | `aigw_alias`, `aigw_backend`, `gen_ai_request_model` | Where each alias points; always 1. For a dashboard's mapping table and for joins. |


## Costs

Every inference call's cost is decided once its usage is known ([configuration](configuration.md#costs)): from the
price the operator configured for the backend's model (`source="local"`), else from the cost the backend reported
itself, as OpenRouter does (`source="provider"`). A call through an alias is recorded under its real model, with
`aigw_alias` beside it, as on the other GenAI metrics. With `costs.enabled: false`, none of these metrics are touched.

`currency` is the ISO 4217 code of the backend's currency (`costs.currency`, or the backend's own). **The unit is in
that label, not the metric's name, because it varies: never add costs up across currencies.** Keep `currency` in
every `by` list, or select one; each backend has exactly one currency, so `by (aigw_backend)` implies it.

`decision` is how a call's cost was decided: `local` (a configured price), `local_over_provider` (a configured price
replaced the backend's own cost), `provider` (the backend's cost), `no_price` (no price applies and the backend
reported none), `no_usage` (a price applies and the call succeeded, but the backend reported no usage, so it can't be
applied), `bad_provider_cost` (the backend's cost wasn't a finite number of at least 0) or `call_failed` (the call
failed or was cancelled before the backend reported its usage or a cost, whether or not a price applies). A call has
failed when its `error_type` is set, an error the backend reported inside a stream included. One that fails after its
usage is priced like any other.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_cost_total` | counter | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias`, `currency`, `source` | Spend, in the currency `currency` names, by everything a GenAI call is labelled with and by where the cost came from. The spend rate is `rate()` of this. |
| `aigw_operation_cost` | histogram | `gen_ai_operation_name`, `gen_ai_provider_name`, `gen_ai_request_model`, `server_address`, `aigw_client`, `aigw_backend`, `aigw_api`, `aigw_alias`, `currency`, `source` | Cost per call (buckets `metrics.buckets.cost`): what a call to a model costs. aigw's counterpart of the proposed `gen_ai.client.operation.cost`. |
| `aigw_cost_decisions_total` | counter | `aigw_backend`, `gen_ai_request_model`, `decision` | How every call's cost was decided: the share of calls without a cost, and which models lack a price. |
| `aigw_cost_clamped_total` | counter | `aigw_backend` | Priced calls whose token counts didn't add up (more cached than input tokens, or more reasoning than output tokens), so a token class was priced at 0. |

How much did client `legacy-app` spend on the models it really used, whatever names it sent?

```promql
sum by (currency, aigw_backend, gen_ai_request_model) (increase(aigw_cost_total{aigw_client="legacy-app"}[1d]))
```

The cost counter and histogram, and the decisions counter, start with a backend's first call, like the other GenAI
metrics, because their model label comes from discovery. The exception is `decision="no_usage"`, which every model with
a price has at zero as soon as aigw knows the model, so an alert on its `increase()` sees the first such call.

## Spending limits

How much of their [spending limits](configuration.md#spending-limits) clients have used. `window` is `daily`, `weekly`
or `monthly`. `reason` is why a call's cost isn't known, as `decision` says above: `no_price`, `no_usage`,
`bad_provider_cost` or `call_failed`.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_client_spending_ratio` | gauge | `aigw_client`, `window` | How much of a client's limit is used, 1 being all of it; more when calls were running as it was reached. Only for the limits a client has, and none with `metrics.labels.client: false`. |
| `aigw_client_spending_uncounted_total` | counter | `aigw_client`, `reason` | Calls of clients with a limit whose cost isn't known, so they count as nothing against it. |
| `aigw_spending_unsaved_clients` | gauge |  | Clients whose spending the last save to the store couldn't write: 0 once a save succeeds, and always without a store or with `store.spending.enabled: false`. |

The ratio is worked out at each scrape, so a reset at midnight shows without a call, and a raised limit at once. Without
a [store](store.md#spending) it also falls to 0 when aigw restarts, because the spending does. It has no currency: the
limit's amounts bring them together, so it can be compared and alerted on across clients
(`AigwClientNearSpendingLimit` does, from 80%). The amounts themselves are in `aigw_cost_total`.

What a change means: `aigw_client_spending_ratio` at 1 or more is a client being refused, as
`aigw_request_rejections_total{reason="spending_limit"}` counts; any `spending_currency` refusal is a limit that lacks a
currency, or a backend the client shouldn't have; `aigw_client_spending_uncounted_total` growing is spending its limit
doesn't see: `no_price` wants a price, `call_failed` is calls that failed or that the client left early.

## Upstream

Every request to a backend: inference attempts and discovery polls. Attempt `outcome` is `ok`, `connect_error`,
`connection_lost`, `timeout`, `status_429`, `status_4xx`, `status_500`, `status_502`, `status_503`, `status_504`,
`status_5xx`, `cancelled`, `response_too_large` (a response that isn't streamed, over `max_response_body`) or
`bad_response` (an answer aigw can't pass on: a 1xx status, or a stream to a request that isn't streamed). Retry `reason` is `connect`, `connection_lost`, `status_429`, `status_502`,
`status_503`, `status_504`, or `status_other` for a status added to `retries.on_status`. Connection `phase` is `dns`, `connect` or `tls`; `reused` is `true` or `false`.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `http_client_request_duration_seconds` | histogram | `aigw_backend`, `server_address`, `http_response_status_code`, `error_type` | Every HTTP request to a backend, inference attempts and discovery polls (semconv http.client.request.duration). |
| `aigw_upstream_attempts_total` | counter | `aigw_backend`, `outcome` | Every attempt at a backend call, by backend and outcome. |
| `aigw_upstream_retries_total` | counter | `aigw_backend`, `reason` | Retries of backend calls, by backend and what failed. |
| `aigw_upstream_retries_exhausted_total` | counter | `aigw_backend` | Backend calls that still failed after the last retry. |
| `aigw_upstream_retry_backoff_seconds` | histogram | `aigw_backend` | Waits between attempts at a backend call, Retry-After included. |
| `aigw_upstream_connections_total` | counter | `aigw_backend`, `reused` | Connections attempts used, new (reused=false) or from the pool (reused=true). |
| `aigw_upstream_connect_duration_seconds` | histogram | `aigw_backend`, `phase` | Setting up new connections to a backend, by phase (dns, connect, tls). |

What a change means: many `reused="false"` connections mean the pool is too small (`pool.max_idle_conns`) or the
backend closes connections; retries without exhausted calls are transient trouble the retries hid.

## Streams

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_streams_active` | gauge | `aigw_backend` | Streams being relayed, by backend. |
| `aigw_stream_events_total` | counter | `aigw_backend`, `aigw_api` | SSE events relayed to clients, by backend and API. |
| `aigw_stream_usage_injected_total` | counter | `aigw_backend` | Streams where aigw asked the backend to report usage (include_usage). |
| `aigw_stream_usage_dropped_total` | counter | `aigw_backend` | Usage chunks held back from clients that didn't ask for them. |
| `aigw_stream_usage_missing_total` | counter | `aigw_backend` | Streams that ended without usage. |

A backend that ignores `stream_options.include_usage` shows up in `aigw_stream_usage_missing_total`; one that rejects
it needs `inject_stream_usage: false`.

## Content capture and events

`signal` is `span` or `event`; `event` is `operation_details` or `exception`.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_content_captured_total` | counter | `signal` | Calls whose content was recorded, by signal (span, event). |
| `aigw_content_bytes_total` | counter | `signal` | Bytes of content recorded, by signal: what capture costs in storage. |
| `aigw_content_truncated_total` | counter | `signal` | Content attributes cut at the size cap, by signal. |
| `aigw_genai_events_total` | counter | `event` | GenAI events emitted, by event (operation_details, exception). |

## Discovery and backends

Poll `outcome` is `ok`, `connect_error`, `timeout`, `bad_status` or `bad_body`; `change` is `added` or `removed`.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_discovery_polls_total` | counter | `aigw_backend`, `outcome` | Every discovery poll, by backend and outcome. |
| `aigw_discovery_duration_seconds` | histogram | `aigw_backend` | Discovery poll latency, by backend. |
| `aigw_discovery_model_changes_total` | counter | `aigw_backend`, `change` | Models appearing in (added) or leaving (removed) a backend's list. |
| `aigw_discovery_last_success_timestamp_seconds` | gauge | `aigw_backend` | When a backend's last discovery poll succeeded, as a Unix time. |
| `aigw_backend_ready` | gauge | `aigw_backend` | 1 once a backend's first discovery poll succeeded (or it has a static model list); until then its models get 503. |
| `aigw_backend_up` | gauge | `aigw_backend` | 1 if a backend's last discovery poll succeeded. |
| `aigw_backend_models` | gauge | `aigw_backend` | Models in a backend's filtered list. |

What a change means: `aigw_backend_up` 0 with `aigw_backend_ready` 1 is a backend whose polls fail while aigw keeps
routing by its last good list; `aigw_backend_ready` 0 means its models get 503.

## Telemetry pipeline

`signal` is `traces` or `logs`. Sampler `decision` is `record` or `drop`; `parent` is `none` (a new trace),
`sampled` or `not_sampled` (a client's trace context and its flag).

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_trace_sampling_decisions_total` | counter | `decision`, `parent` | Sampler decisions on spans that start or join a trace, by decision (record, drop) and parent (none, sampled, not_sampled). |
| `aigw_telemetry_exports_total` | counter | `signal`, `outcome` | OTLP export calls, by signal (traces, logs) and outcome (ok, error). |
| `aigw_telemetry_exported_items_total` | counter | `signal` | Spans and log records handed to the exporter, by signal. |
| `aigw_telemetry_export_duration_seconds` | histogram | `signal` | OTLP export latency, by signal. |
| `aigw_telemetry_dropped_items_total` | counter | `signal` | Spans and log records dropped before export because the queue was full, by signal. |
| `aigw_telemetry_queue_items` | gauge | `signal` | Spans and log records waiting for export, by signal. |

What a change means: dropped items mean the export can't keep up or the endpoint is down (`aigw_telemetry_exports_total`
with `outcome="error"`); `parent="not_sampled"` with `decision="record"` counts clients that asked not to be traced
and were, because the sampler is the operator's.

## Logs

`level` is `TRACE`, `DEBUG`, `INFO`, `NOTICE`, `WARN`, `ERROR` or `CRITICAL`; `component` is one of the logging
components.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_log_messages_total` | counter | `level`, `component` | Log lines written, by level and component. |

## Web UI

The web UI's own work ([web UI](web-ui.md)); its routes are in the [HTTP](#http) metrics too, and its logins in
`aigw_auth_attempts_total{realm="ui"}`. Its labelled series exist only with `ui.enabled`; the unlabelled ones are
always there, at 0 without the UI, and so is `aigw_clients`, which counts the config file's clients too.

`reason` on `aigw_ui_session_ends_total` is `logout`, `idle` (unused for `ui.auth.session.idle_timeout`), `lifetime`
(past `max_lifetime`) or `capacity` (the oldest, pushed out at `max_sessions`). On `aigw_ui_refused_total` it's
`unknown_host` (without auth, a host name not aigw's), `cross_site` (a write from another site's page), `not_json`
(a write whose body isn't JSON) or `unauthenticated` (no session, or a wrong credential).

A stream is refused for `limit` (`ui.stream.max_streams` open). It ends for `client_gone` (the page went),
`slow` (it fell `ui.stream.buffer` frames behind), `session_ended` (logout or expiry), `shutdown`, or
`write_timeout` (a write didn't complete within `server.write_timeout`). `event` is `snapshot`, `requests`,
`stats`, `backends`, `aliases`, `server`, `clients`, `ping` or `bye` ([the stream](web-ui.md#the-stream)).

With a kept view ([store](store.md#the-live-view)), `kind` on `aigw_ui_restored_total` is `requests`, `groups`
(totals), `slots` (history) or `sessions`, and `result` is `restored` or `dropped`: removed from the config,
unreadable, too old, or kept at another `ui.history.resolution`; a session expired, or its user removed or with
other credentials. `aigw_ui_persist_dropped_total` growing means saves keep failing while the store answers pings
(the store's operations say why); the shipped rules' `AigwLiveViewNotSaved` watches the last save's time.

Admins' actions ([store](store.md#clients)): `action` is `client_create`, `client_update`, `client_delete`, `token_add`,
`token_revoke`, `basic_set`, `basic_remove`, `client_export`, `credential_generate`, `models_preview` (the client
form's preview of the models a draft restriction leaves; it changes nothing) or `live_reset`, and `result` is
`ok`, `invalid` (refused: what to change is in the answer), `conflict` (the client changed since it was read, or its
name is taken), `forbidden` (the user isn't an admin), `not_found` or `store_error` (the store didn't write it; nothing
changed). `source` on `aigw_clients` is `file` or `store`; `reason` on `aigw_clients_held_back` is `file_defines` (the
config file defines a client of that name, and the file's wins) or `invalid` (it no longer fits the file).

When an admin deletes a client, its series go with it, so `/metrics` doesn't grow as clients come and go:
`sum(rate(…))` is unaffected, but a sum of raw counters drops by the deleted client's counts.

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_ui_sessions` | gauge |  | Web UI sessions now. |
| `aigw_ui_session_ends_total` | counter | `reason` | Web UI sessions ended, by reason (logout, idle, lifetime, capacity). |
| `aigw_ui_refused_total` | counter | `reason` | Web UI requests refused before their handler, by reason (unknown_host, cross_site, not_json, unauthenticated). |
| `aigw_ui_streams` | gauge |  | Web UI streams open now: one per open page. |
| `aigw_ui_streams_refused_total` | counter | `reason` | Web UI streams refused, by reason (limit: ui.stream.max_streams were open). |
| `aigw_ui_stream_ends_total` | counter | `reason` | Web UI streams ended, by reason (client_gone, slow, session_ended, shutdown, write_timeout). |
| `aigw_ui_stream_events_total` | counter | `event` | Events written to web UI streams, all streams together, by event. |
| `aigw_ui_stream_bytes_total` | counter |  | Bytes written to web UI streams, all streams together. |
| `aigw_ui_frame_duration_seconds` | histogram |  | Building and encoding one frame of the live view's changes, once for every stream. |
| `aigw_ui_recent_requests` | gauge |  | Finished requests the live view keeps (up to ui.recent_requests). |
| `aigw_ui_persist_pending` | gauge |  | Finished requests waiting for the next save of the kept live view (store.live). |
| `aigw_ui_persist_dropped_total` | counter |  | Finished requests dropped unsaved because saves of the kept live view kept failing. |
| `aigw_ui_persist_last_save_timestamp_seconds` | gauge |  | When the last save of the kept live view succeeded, as a Unix time. |
| `aigw_ui_actions_total` | counter | `action`, `result` | Admin actions in the web UI, by action and result. |
| `aigw_clients` | gauge | `source` | Clients in force, by source (file: the config file; store: made in the web UI). |
| `aigw_clients_held_back` | gauge | `reason` | Clients in the store not loaded, by reason. |
| `aigw_ui_restored_total` | counter | `kind`, `result` | What startup brought back of the kept live view and sessions, by kind (requests, groups, slots, sessions) and result (restored, dropped). |

What a change means: `unknown_host` means someone reaches an open UI by a name it doesn't know (add it to
`ui.allowed_hosts`) or a page tries to (DNS rebinding); `cross_site` is a page on another site trying to act through
someone's browser; a run of `unauthenticated` with `aigw_auth_attempts_total{realm="ui",result="wrong_secret"}` is
someone guessing passwords. `slow` ends mean pages that can't keep up (a slow link, or a reverse proxy buffering
the stream); `aigw_ui_frame_duration_seconds` growing means the live view costs more CPU as traffic grows.

## Store

The store, when aigw has one ([store](store.md)). Its labelled series exist only with `store.driver` set; the
unlabelled ones are always there, at 0 without a store.

`operation` is `open` (opening the store at startup, its lock included), `migrate` (one migration applied), `backup`
(the copy taken before migrating an existing store), `ping` (the health check's heartbeat write), `live_load`,
`live_save` and `live_reset` (the web UI's kept live view), `sessions_save`, `sessions_load` and `sessions_clear` (its
kept sessions), `clients_load`, `clients_revision`, `client_create`, `client_update` and `client_delete` (clients made
in the web UI), `audit_record`, `audit_read` and `audit_prune` (their audit), or `spending_load`, `spending_save` and
`spending_clear` (what clients spent; cleared at a start with `store.spending` off). `outcome` is `ok`, `error`,
`timeout` (past `store.timeout`, or a ping past `store.ping_timeout`), `conflict` (a change that conflicts with what the
store holds), `not_found` (about something it doesn't hold) or `locked` (another aigw holds the store). `surface` is
where a request was refused while the store was down: `api`, `metrics`, `ui_action` (a web UI action that needs the
store) or `other` (unknown paths, and the root for anything but a browser).

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_store_info` | gauge | `driver` | The store aigw keeps state in, by driver; always 1. No series without a store. |
| `aigw_store_schema_version` | gauge |  | The store's schema version. |
| `aigw_store_size_bytes` | gauge |  | The store's size, as the last successful ping found it, when the provider can tell. |
| `aigw_store_operations_total` | counter | `operation`, `outcome` | Store operations, by operation and outcome. |
| `aigw_store_operation_duration_seconds` | histogram | `operation` | How long store operations took, by operation. |
| `aigw_store_outages_total` | counter |  | Times the store went down while aigw ran: a ping failed, and aigw started refusing requests. |
| `aigw_store_down_seconds_total` | counter |  | Time the store has been down since aigw started, counted when it comes back: how much service it cost. |
| `aigw_store_refused_total` | counter | `surface` | Requests refused because the store was down, by surface. |

While the store is down, `/metrics` itself answers 503, so no metric can say "down" during an outage: the failing
scrape says it, `up` drops to 0, and a generic "target down" alert fires (the shipped rules have `AigwDown`). That's
why there's no gauge for the store being up: it could only ever be scraped as 1. The counters say afterwards how
many outages there were, how long they lasted and what they refused (`AigwStoreOutage`), and the web UI shows the
store's state live.

## Config, build and lifecycle

`setting` is `metrics_auth_none`, `anonymous_access`, `insecure_skip_verify` (with its backend),
`otlp_insecure_skip_verify`, `content_capture`, `trace_logging`, `ui_auth_none` (the web UI is open) or
`ui_insecure_cookie` (its session cookie is never `Secure`).

| Metric | Type | Labels | Records |
|---|---|---|---|
| `aigw_build_info` | gauge | `version`, `revision`, `goversion` | Build metadata; always 1. |
| `aigw_config_info` | gauge | `hash` | The config in force, as a hash of the effective config without secrets; always 1. |
| `aigw_config_load_timestamp_seconds` | gauge |  | When the config was loaded, as a Unix time. |
| `aigw_config_clients` | gauge |  | Clients in the config file (clients made in the web UI are in aigw_clients). |
| `aigw_config_backends` | gauge |  | Backends configured. |
| `aigw_config_aliases` | gauge |  | Aliases configured. |
| `aigw_config_prices` | gauge |  | Price entries configured, across backends. |
| `aigw_config_relaxed_security` | gauge | `setting`, `aigw_backend` | 1 for each security relaxation in force, by setting (and backend, for insecure_skip_verify). |
| `aigw_ready` | gauge |  | What /readyz answers: 1 ready, 0 not. |
| `aigw_shutting_down` | gauge |  | 1 while aigw drains requests at shutdown. |
| `aigw_shutdown_cut_requests_total` | counter |  | Requests still running when the shutdown grace ran out. |

Plus the Go runtime's `go_*`, the process's `process_*`, and the handler's own `promhttp_*` metrics.
