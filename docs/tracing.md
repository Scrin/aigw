# Tracing, events and content capture

aigw traces requests with OpenTelemetry and exports spans, and optionally log records, over OTLP (HTTP or gRPC) to a
backend such as Grafana Tempo, Loki or an OpenTelemetry Collector. It follows OpenTelemetry's GenAI semantic
conventions, pinned at **v0.1.0** of
[open-telemetry/semantic-conventions-genai](https://github.com/open-telemetry/semantic-conventions-genai), still
marked Development, and the HTTP conventions.

Traces cover most of what happens, not strictly everything; the complete record is the [metrics](metrics.md).

## What is traced

| What | Default | Switch |
|---|---|---|
| Requests to the API, including those refused at authentication or routing | on | always, while tracing is on |
| Discovery polls, each its own root span (`discover`, with `aigw.backend`, and `aigw.discovery.alias_targets_missing` when aliases target the backend) holding the HTTP CLIENT span of the poll | on | `telemetry.traces.discovery` |
| Probes (`/healthz`, `/readyz`) | off | `telemetry.traces.probes` |
| `/metrics` scrapes | off | `telemetry.traces.metrics_scrapes` |
| The web UI's API requests (never its files), with the UI user who made them in `aigw.ui.user`: with the store's spans below, the trace-side record of an admin's action | off | `telemetry.traces.ui` |
| The store's work no traced request caused: opening it, its health checks (every `store.ping_interval`), the live view's saves (every `store.live.flush_interval`) and restore, sessions kept and restored, clients loaded and reloaded, what they spent loaded and saved (every `store.spending.flush_interval` when something was), the audit's pruning, and admins' changes whose UI request isn't traced. CLIENT spans `store <operation>`, named as `aigw_store_operations_total`'s operations, with `db.system.name`, `db.operation.name` and `error.type` on failure, and no SQL or values; migrating and the copy before it are counted inside `store open`. Store work a traced request causes is a child of its span, whatever the switch | off | `telemetry.traces.store` |

Deliberately not spans, and where they show instead:

| Not a span | Shows in |
|---|---|
| Each stream chunk | `aigw_stream_events_total` and `…time_per_output_chunk`; time to first chunk and the chunk count (`aigw.chunks`) on the GenAI span |
| Basic-auth cache lookups and password-check waits | `aigw_auth_cache_*`, `aigw_password_check_*`; `aigw.auth.cache` and `aigw.auth.wait` on the SERVER span |
| Retry waits | `aigw_upstream_retry_backoff_seconds`; the gaps between attempt spans |
| Telemetry exports | `aigw_telemetry_*` (an export can't trace itself) |
| Config loading | `aigw_config_*` and a NOTICE log line |
| Alias resolution, an in-memory lookup | `aigw.alias.name` on the SERVER and GenAI spans; the `aigw_alias` label |
| Log lines | `aigw_log_messages_total`; each line carries `trace_id` |

## Tracing everything

To record every span aigw can make:

```yaml
telemetry:
  otlp: { endpoint: "https://otel.example.com:4318" }
  traces:
    enabled: true
    sampler: { type: always_on }   # or the default, traceidratio at 1.0
    discovery: true                # on by default
    probes: true
    metrics_scrapes: true
    ui: true
    store: true
```

For prompts and responses too, add `capture_content: SPAN_AND_EVENT` (or `SPAN_ONLY`) with `logs: { enabled: true }`
for the events, and make sure no backend's or client's `capture_content` lowers it.

## The spans of an inference request

1. **SERVER** `POST /v1/chat/completions`: `http.request.method`, `http.route`, `http.response.status_code`, `url.path`,
   `client.address` (the socket's, or `X-Forwarded-For`'s from a trusted proxy), `user_agent.original`, and aigw's
   `aigw.client`, `aigw.api`, `aigw.model` and `aigw.alias.name` ([below](#aliases)). A refusal records its real reason
   in `error.type`, e.g. `backend_not_allowed` or `model_not_allowed`, though the client got a plain 404 ([restricting
   models](configuration.md#restricting-models)); `spending_limit`, with the used-up limit's window in
   `aigw.spending.window` (`daily`, `weekly` or `monthly`), or `spending_currency`, for a client's [spending
   limit](configuration.md#spending-limits); `store_unavailable` while a configured store is down, and `auth_superseded`
   for a credential that checked out just as an admin deleted or disabled its client.
2. **CLIENT** `chat gemma4:e2b` (`{gen_ai.operation.name} {gen_ai.request.model}`): the GenAI inference span for the
   logical call, covering every attempt and retry wait, as the backend saw it:
   - `gen_ai.operation.name` (`chat` for chat completions and responses, `embeddings`), `gen_ai.provider.name`
     (from the API used: `openai`, unless the backend's `provider` overrides it), `gen_ai.request.model`,
     `gen_ai.request.stream`, `openai.api.type` (`chat_completions` or `responses`);
   - the request's parameters when present: `gen_ai.request.temperature`, `.top_p`, `.max_tokens`, `.seed`,
     `.stop_sequences`, `.frequency_penalty`, `.presence_penalty`, `.choice.count`, `.reasoning.level`,
     `gen_ai.request.previous_response.id`;
   - the response: `gen_ai.response.id`, `gen_ai.response.model`, `gen_ai.response.finish_reasons`,
     `gen_ai.response.time_to_first_chunk`;
   - usage: `gen_ai.usage.input_tokens`, `.output_tokens`, `.cache_read.input_tokens`,
     `.cache_write.input_tokens`, `.reasoning.output_tokens`;
   - `server.address`, `server.port`, `error.type`, `aigw.backend`, `aigw.attempts`, `aigw.chunks`, and
     `aigw.alias.name` for a call through an alias;
   - the call's cost (`aigw.cost.*`, [below](#costs));
   - content, when the call's capture mode includes spans.
3. **CLIENT** `POST`, one per attempt beneath the GenAI span: `http.request.method`, `url.full` (without
   credentials), `server.address`, `server.port`, `http.response.status_code`, `error.type`, and
   `http.request.resend_count` on retries. There is always at least one, so a trace has the same shape with or
   without retries.

The `traceparent` sent to the backend names the attempt's span, so a backend that traces (vLLM with its OTLP
tracing on, for one) puts its spans under the attempt that reached it.

## Aliases

`aigw.model` is the model the request was routed to, as `<backend>/<model>`, whatever name the client used. A
request whose model doesn't resolve to a backend keeps the name as sent. The request log line's `model` follows the
same rule.

| Client sends | `aigw.model` |
|---|---|
| `ollama/gemma4:e2b` | `ollama/gemma4:e2b` |
| `gemma4:e2b`, with `routing.default_backend: ollama` | `ollama/gemma4:e2b` |
| `chat`, an alias of `ollama/gemma4:e2b` | `ollama/gemma4:e2b`, also when the request is refused |
| `gemma4:e2b` with no default backend, or `nosuch/x` | the name as sent: it doesn't resolve |

Before aliases, a request sent unprefixed to the default backend was recorded without the prefix; it now carries it,
so a model has one name in `aigw.model` however clients refer to it.

A call through an alias is recorded exactly as a direct call to its target: the SERVER span, the GenAI span (its
name, `gen_ai.request.model` and every other attribute), the attempt spans and the events hold the same values. The
alias is added as `aigw.alias.name` on the SERVER and GenAI spans and on both GenAI events, and as `alias` on the log
line; attempt spans are the backend's view and don't get it. In Tempo, `{ span.aigw.alias.name != nil }` finds
aliased requests and `{ span.aigw.client = "legacy-app" && span.aigw.model = "vllm/Qwen/Qwen3-8B" }` finds a client's
requests to a model whichever name it sent; in Loki the attribute is `aigw_alias_name`. Only the response's `model`
names the alias, because that's what the client reads ([configuration](configuration.md#aliases)).

## Costs

The GenAI span carries the call's cost, and so do both GenAI events ([configuration](configuration.md#costs)):

- `aigw.cost.amount` (double), `aigw.cost.currency` (an ISO 4217 code: the backend's currency) and
  `aigw.cost.source` (`local` for a configured price, `provider` for the backend's own cost);
- for a `local` cost, its breakdown by token class: `aigw.cost.input`, `aigw.cost.cache_read`,
  `aigw.cost.cache_write`, `aigw.cost.output`, `aigw.cost.reasoning`, and the per-call `aigw.cost.request`;
- for a BYOK cost through OpenRouter, `aigw.cost.upstream`: the provider's part of the amount;
- when the cost isn't known, `aigw.cost.missing` instead, with the reason: `no_price`, `no_usage`,
  `bad_provider_cost` or `call_failed`.

With `costs.enabled: false`, none of these are set. In Loki they arrive as `aigw_cost_amount`, `aigw_cost_currency`,
and so on.

The GenAI conventions (v0.1.0, and their main branch as of December 2026) define no cost attributes. A proposal,
[semantic-conventions-genai #443](https://github.com/open-telemetry/semantic-conventions-genai/pull/443), would add
`gen_ai.usage.cost.amount`, `.currency` and `.source` (`provider` or `local`), and #484 a per-class breakdown.
aigw's names are shaped like those, so that adding the `gen_ai.usage.cost.*` names once the conventions release them
is a rename, not a redesign.

## Propagation and the trace ID

W3C Trace Context and Baggage: a client's `traceparent` is continued, else a new trace starts, and the context is
sent on to the backend. `OTEL_PROPAGATORS` can narrow this to `tracecontext`, `baggage`, or `none`.

Every traced response carries two headers, each switchable (`server.trace_headers`):

- `traceresponse: 00-<trace-id>-<span-id>-<flags>`, the SERVER span in `traceparent` form. W3C Trace Context Level 2
  doesn't define this header; it follows the earlier Level 2 drafts.
- `X-Trace-Id: <trace-id>`, easy to copy into Tempo's search.

## Sampling

The sampler is the operator's. Its types mirror `OTEL_TRACES_SAMPLER`: `always_on`, `always_off`, `traceidratio`,
`parentbased_always_on`, `parentbased_always_off`, `parentbased_traceidratio`.

aigw's default is `traceidratio` with ratio 1.0: every request is recorded **whatever the client's sampled flag
says**. The client's trace ID is still continued, and the backend gets `sampled=1` for recorded requests. This
differs from OpenTelemetry's usual default (`parentbased_always_on`) on purpose: what is recorded is the operator's
decision, not the client software's. An operator who wants clients' decisions respected picks a `parentbased_*`
sampler. When a client didn't record its side, its trace in Tempo starts at aigw's SERVER span, under a parent that
isn't there; that's expected. `aigw_trace_sampling_decisions_total` counts the decisions.

## Content capture

Prompts and responses are recorded only when the operator turns capture on; nothing a client sends (headers, request
fields such as `store: false`, baggage, its sampled flag) changes it.

- **Modes**, from the conventions: `NO_CONTENT` (default), `SPAN_ONLY`, `EVENT_ONLY`, `SPAN_AND_EVENT`.
- **Where it's set**: `telemetry.capture_content` (or `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT` when the file
  doesn't set it), `backends[].capture_content`, and `clients[].capture_content`. For each call the client's setting
  wins, then the backend's, then the global one.
- **What's captured**: `gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.system_instructions`, and
  `gen_ai.tool.definitions` (only when the call captures content), in the conventions' role/parts structure. For a
  stream, the output is assembled from its chunks.
- **Where it goes**: on the GenAI span as JSON strings, which the conventions allow and which tracing backends index
  as text; on events in structured form, as the conventions require.
- **Cap**: each attribute at most `telemetry.capture_content_max_bytes` (64 KiB by default); a cut value is marked
  `aigw.content.truncated=true` and counted in `aigw_content_truncated_total`.

Content often holds personal data, and users aren't asked: see [operations](operations.md#content-capture-and-personal-data).

## GenAI events

With `telemetry.logs.enabled`, aigw exports log records over OTLP beside the spans, correlated with the GenAI span by
trace and span ID:

- `gen_ai.client.inference.operation.details`, severity DEBUG: a call's GenAI attributes and its content. By default
  emitted only for calls whose capture mode includes events (`telemetry.logs.details_events: content_only`); `always`
  emits one for every call.
- `gen_ai.client.inference.exception`, severity WARN: a failed inference, with `exception.type` and
  `exception.message`, whenever log export is on.

Both carry `aigw.alias.name` for a call through an alias. Each event's name is in OTLP's event name field, as the
conventions ask, and in an `event.name` attribute too:
some log stores, Loki behind the OpenTelemetry Collector among them, drop the field. In Loki the attribute arrives as
`event_name`, e.g. `{service_name="aigw"} | event_name="gen_ai.client.inference.exception"`.

`telemetry.logs.app_logs: true` sends aigw's own log lines over the same exporter too; they still go to stdout.

## Environment variables

The standard OpenTelemetry variables are read as well as the config file. **The file wins**: a variable only fills a
setting the file leaves unset. `aigw check-config` prints every telemetry setting with its source (file, variable or
default), secrets masked.

- `OTEL_SDK_DISABLED`, `OTEL_TRACES_EXPORTER` and `OTEL_LOGS_EXPORTER` (`otlp` or `none`);
- `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES`;
- `OTEL_EXPORTER_OTLP_ENDPOINT` (a base URL), `OTEL_EXPORTER_OTLP_PROTOCOL`, `_HEADERS`, `_TIMEOUT` (milliseconds),
  `_COMPRESSION`, `_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and their `OTEL_EXPORTER_OTLP_TRACES_*` and
  `OTEL_EXPORTER_OTLP_LOGS_*` forms (a per-signal endpoint is used as it is);
- `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG`;
- `OTEL_PROPAGATORS`;
- `OTEL_BSP_MAX_QUEUE_SIZE`, `_MAX_EXPORT_BATCH_SIZE`, `_SCHEDULE_DELAY`, `_EXPORT_TIMEOUT`, and the same
  `OTEL_BLRP_*` for log records;
- `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT`. A value that isn't a mode means `NO_CONTENT`, as the conventions ask,
  and a warning at startup.

## The pipeline's own health

aigw batches spans and log records itself, so it can report what it drops: `aigw_telemetry_queue_items`,
`aigw_telemetry_dropped_items_total`, `aigw_telemetry_exports_total` and `aigw_telemetry_export_duration_seconds`.
Export failures are logged at most once a minute.
