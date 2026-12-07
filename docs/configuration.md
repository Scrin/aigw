# Configuration reference

aigw reads one YAML file: the one `--config` names, else the one `$AIGW_CONFIG` names, else `/etc/aigw/aigw.yaml`.
[`deploy/aigw.example.yaml`](../deploy/aigw.example.yaml) shows every key.

- **Strict.** A key the schema doesn't know, a wrong type, or a contradiction stops startup with a message naming the
  key and what to change. `aigw check-config` runs the same checks without serving, including reading every secret,
  and prints every effective setting with where its value came from.
- **Sane defaults.** Every setting has one; the smallest working config is below.
- **Overrides where they belong.** Settings about one backend or one client can be set on it and override the global
  value; an unset override inherits.
- **Secrets are never inline.** Client and `/metrics` credentials are stored as hashes (`aigw token`, `aigw hash`);
  backend credentials and fixed header values are read from a file or an environment variable at startup.
- **Restart to apply.** The file is read once at startup.
- **Environment variables.** Only secret references and the standard `OTEL_*` variables are read from the
  environment; the `OTEL_*` ones fill telemetry settings the file leaves unset ([tracing](tracing.md#environment-variables)).

Durations are written as Go writes them (`500ms`, `10s`, `2m`, `1h30m`); sizes as `64KiB`, `32MiB`, `1GB` or a plain
number of bytes.

## The smallest config

```yaml
clients:
  - name: laptop-agent
    bearer_token_hashes: ["sha256:…"]   # from `aigw token`
metrics:
  auth:
    bearer_token_hashes: ["sha256:…"]   # from `aigw token`
backends:
  - name: ollama
    apis:
      openai: { base_url: "http://ollama.example.com:11434/v1" }
```

This serves the API and `/metrics` on `:8080`, discovers Ollama's models every 60 seconds, and records every metric.
Tracing turns on once an OTLP endpoint is set, in the file or with `OTEL_EXPORTER_OTLP_ENDPOINT`.

## Server

| Key | Default | Description |
|---|---|---|
| `server.listen` | `:8080` | The API's address. Plain HTTP: put a reverse proxy in front for TLS ([operations](operations.md#tls-and-the-network)). |
| `server.base_path` | none | A prefix for every route, e.g. `/aigw`, for a proxy that routes by path. Clients then use `https://host/aigw/v1`. |
| `server.max_request_body` | `32MiB` | The largest request body a client may send; a client's `max_request_body` overrides it. Larger bodies get 413. |
| `server.read_header_timeout` | `10s` | How long a client may take to send its request headers. |
| `server.idle_timeout` | `2m` | How long an idle keep-alive connection stays open. There's no write timeout: streams can be long. |
| `server.shutdown_grace` | `30s` | How long requests may finish after a shutdown starts; requests still running then are cancelled and counted. |
| `server.trusted_proxies` | none | Addresses or CIDR ranges whose `X-Forwarded-For` sets a request's client address. Others' headers are ignored. |
| `server.paths.healthz` | `/healthz` | The liveness probe: 200 while the process serves. Unauthenticated. |
| `server.paths.readyz` | `/readyz` | The readiness probe: 200 when ready by `server.readiness`, else 503. Unauthenticated. |
| `server.readiness` | `any_backend` | When aigw is ready: `any_backend` (one backend's models are known), `all_backends`, or `always`. Never during shutdown. |
| `server.trace_headers.traceresponse` | `true` | Return `traceresponse: 00-<trace-id>-<span-id>-<flags>` on every traced response. |
| `server.trace_headers.x_trace_id` | `true` | Return `X-Trace-Id: <trace-id>` on every traced response. |
| `server.cors.allowed_origins` | `["*"]` | The origins whose pages may call the API from a browser: `*` for any, or origins such as `https://chat.example.com`. An empty list turns CORS off. Preflights (`OPTIONS`) are answered without credentials; responses never allow credentials, as clients send their token themselves. |
| `server.cors.allowed_headers` | the preflight's | The request headers browsers may send. Without a list, aigw allows the headers a preflight asks for (`Authorization` must be named, not wildcarded). |
| `server.cors.max_age` | `10m` | How long browsers may cache a preflight's answer. |

## Clients and authentication

A client is a name and one or both credentials. The name labels metrics, spans and log lines.

| Key | Default | Description |
|---|---|---|
| `clients[].name` | (required) | Letters, digits, `.`, `_` or `-`. |
| `clients[].bearer_token_hashes` | none | Hashes of the tokens the client sends as `Authorization: Bearer <token>`, from `aigw token`. Several allow rotation with overlap. |
| `clients[].basic.username` | none | The client's Basic-auth username, unique across clients. |
| `clients[].basic.password_hash` | none | The argon2id hash of its password, from `aigw hash`. |
| `clients[].backends` | every backend | The backends the client may use. A request for any other gets the same 404 as an unknown backend. An empty list is an error. |
| `clients[].capture_content` | inherit | Content capture for this client's calls; wins over the backend's and the global setting ([tracing](tracing.md#content-capture)). |
| `clients[].max_request_body` | `server.max_request_body` | This client's body limit. |
| `clients[].streaming.forward_usage` | `streaming.forward_usage` | This client's usage chunks. |
| `auth.realm` | `aigw` | The realm in `WWW-Authenticate` on 401s. |
| `auth.cache.ttl` | `5m` | How long a successful Basic-auth check is remembered, so the next request doesn't pay for argon2id. `0` turns the cache off. |
| `auth.cache.max_entries` | `10000` | The cache's size; the least recently used entry goes first. |
| `auth.password_check_concurrency` | `0` (CPUs) | How many argon2id checks run at once; others wait, so a flood of attempts can't exhaust memory. |
| `auth.anonymous.client` | off | A client in `clients` that requests without any credentials act as. Requests with wrong credentials still get 401. A security relaxation: logged at startup and shown in `aigw_config_relaxed_security`. |

Bearer tokens are high-entropy, so they're checked by SHA-256; Basic-auth passwords may not be, so they're checked
by argon2id, with OWASP's recommended parameters. Comparisons are constant-time, and a missing user takes as long
as a wrong password.

## Metrics

| Key | Default | Description |
|---|---|---|
| `metrics.auth.bearer_token_hashes` | none | Hashes of the tokens a scraper sends. A credential of its own: client credentials don't open `/metrics`. |
| `metrics.auth.basic.username` | none | A Basic-auth username for scrapers. |
| `metrics.auth.basic.password_hash` | none | Its argon2id hash. |
| `metrics.auth` | (required) | A credential block as above, or `none` to leave `/metrics` open. Without either, startup fails. `none` is a security relaxation. |
| `metrics.path` | `/metrics` | Where metrics are served. |
| `metrics.listen` | the API listener | A separate address for `/metrics`, e.g. `:9090`. The base path doesn't apply there. |
| `metrics.native_histograms` | `false` | Also expose Prometheus native histograms beside the classic buckets. |
| `metrics.labels.client` | `true` | `false` leaves the `aigw_client` label empty, which Prometheus treats as absent, to cut cardinality. |
| `metrics.labels.model` | `true` | `false` leaves the `gen_ai_request_model` label empty. |
| `metrics.labels.alias` | `true` | `false` leaves the `aigw_alias` label empty on the request metrics, so aliases add no series there. The per-alias metrics (`aigw_alias_target_available`, `aigw_alias_info`) keep the alias's name: they have one series per alias anyway ([metrics](metrics.md#aliases)). |
| `metrics.buckets.duration` | 0.1 s to 600 s | Buckets for durations, in seconds. |
| `metrics.buckets.tokens` | 16 to 262 144 | Buckets for tokens per operation. |

Metrics can't be switched off: they are the complete record of what aigw does ([metrics](metrics.md)).

## Backends

| Key | Default | Description |
|---|---|---|
| `backends[].name` | (required) | The model prefix: lowercase letters, digits, `_` or `-`. `ollama/gemma4:e2b` goes to the backend named `ollama`. |
| `backends[].apis` | (required) | The APIs the backend speaks, each with its base URL. The MVP knows `openai`. |
| `backends[].apis.<api>.base_url` | (required) | The API's base URL, e.g. `http://ollama.example.com:11434/v1`; aigw appends `/chat/completions` and so on. |
| `backends[].auth.bearer.token_file` | none | A file holding the token aigw sends as `Authorization: Bearer`. |
| `backends[].auth.bearer.token_env` | none | Or an environment variable holding it. |
| `backends[].auth.basic.username` | none | The Basic-auth username aigw sends. |
| `backends[].auth.basic.password_file` | none | A file holding its password. |
| `backends[].auth.basic.password_env` | none | Or an environment variable holding it. |
| `backends[].tls` | system roots | Client TLS for an `https` backend ([TLS](#tls)). `insecure_skip_verify` is a security relaxation. |
| `backends[].timeouts.connect` | `timeouts.connect` | |
| `backends[].timeouts.request` | `timeouts.request` | |
| `backends[].timeouts.stream_idle` | `timeouts.stream_idle` | |
| `backends[].retries.max` | `retries.max` | |
| `backends[].retries.initial_backoff` | `retries.initial_backoff` | |
| `backends[].retries.max_backoff` | `retries.max_backoff` | |
| `backends[].retries.on_status` | `retries.on_status` | |
| `backends[].discovery.enabled` | `true` | `false` for a backend without `/v1/models`: list its `models`, or set `unknown_models: forward`. |
| `backends[].discovery.interval` | `discovery.interval` | How often the model list is polled. |
| `backends[].discovery.timeout` | `discovery.timeout` | How long one poll may take. |
| `backends[].discovery.include` | all | Glob patterns (`*`, `?`, `[…]`) a model must match to be served. |
| `backends[].discovery.exclude` | none | Glob patterns that drop matching models. |
| `backends[].discovery.models` | none | The static model list, with `enabled: false`. Ready at startup: such a backend never answers 503. |
| `backends[].discovery.unknown_models` | `reject` | `forward` passes model names that aren't in the list through to the backend, which decides. Their metric label is `other`. |
| `backends[].headers.forward_to_backend` | none | Client request headers forwarded to this backend, besides the global list. |
| `backends[].headers.forward_to_client` | none | Backend response headers forwarded to the client, besides the global list. |
| `backends[].headers.set` | none | Fixed headers added to every request to this backend: `Name: { value_file: … }` or `{ value_env: … }`, never inline. |
| `backends[].capture_content` | inherit | Content capture for calls to this backend, unless the client's own setting says otherwise. |
| `backends[].inject_stream_usage` | `inject_stream_usage` | Ask the backend for usage in streams (`stream_options.include_usage`). Turn off for a backend that rejects it; its streams then have no token counts. |
| `backends[].pool.max_idle_conns` | `pool.max_idle_conns` | |
| `backends[].pool.max_conns` | `pool.max_conns` | |
| `backends[].pool.idle_conn_timeout` | `pool.idle_conn_timeout` | |
| `backends[].proxy_url` | `HTTPS_PROXY` / `NO_PROXY` | An HTTP, HTTPS or SOCKS5 proxy for this backend. |
| `backends[].provider` | from the API (`openai`) | Overrides the `gen_ai.provider.name` value on this backend's spans and metrics. |

### Defaults every backend inherits

| Key | Default | Description |
|---|---|---|
| `timeouts.connect` | `10s` | Setting up a connection. |
| `timeouts.request` | `10m` | A whole call, every attempt and wait included. Large local models may need more. |
| `timeouts.stream_idle` | `2m` | The longest gap between two chunks of a stream. |
| `retries.max` | `3` | Retries after the first attempt, so up to 4 attempts; `0` turns retries off. |
| `retries.initial_backoff` | `500ms` | The first wait; waits grow exponentially, with full jitter. |
| `retries.max_backoff` | `10s` | The longest wait; also caps a backend's `Retry-After`. |
| `retries.on_status` | `[429, 502, 503, 504]` | Backend statuses that are retried. Connection failures are always retried; 500 and other 4xx never are. |
| `discovery.interval` | `60s` | |
| `discovery.timeout` | `10s` | |
| `pool.max_idle_conns` | `32` | Idle connections kept per backend. |
| `pool.max_conns` | `0` (no limit) | Connections per backend at most. |
| `pool.idle_conn_timeout` | `90s` | How long an idle connection is kept. |
| `inject_stream_usage` | `true` | |

A call is retried only while nothing has reached the client: a stream is never retried once its first event is
relayed. A retry after the backend received the request can make it generate twice, and can leave an orphaned stored
response for `POST /v1/responses` with `store: true`.

### TLS

The same block configures client TLS for backends (`backends[].tls`) and OTLP endpoints (`telemetry.otlp.tls`).

| Key | Default | Description |
|---|---|---|
| `tls.ca_file` | system roots | A PEM file of the CAs to trust. |
| `tls.cert_file` | none | A client certificate, with `key_file`. |
| `tls.key_file` | none | Its key. |
| `tls.server_name` | the URL's host | The name to verify the server's certificate against. |
| `tls.insecure_skip_verify` | `false` | Don't verify the server's certificate. A security relaxation. |

## Routing and responses

| Key | Default | Description |
|---|---|---|
| `routing.default_backend` | none | The backend for model names without a prefix, for clients that can't add one. `/v1/models` still lists prefixed IDs only. Such requests are recorded under the prefixed ID (`aigw.model`, the log line's `model`), as every request is. |
| `routing.rewrite_response_model` | `true` | Rewrite `model` in responses and every stream chunk to the model the client asked for: a prefixed ID, an unprefixed one, or an alias. |
| `routing.rewrite_owned_by` | `true` | Set `owned_by` in `/v1/models` to the backend's name. |
| `streaming.forward_usage` | `when_requested` | `when_requested` forwards the usage chunk aigw asked the backend for only to clients that asked for it too; `always` forwards it to every client. |
| `headers.forward_to_backend` | none | Client request headers forwarded to every backend, besides `Content-Type`, `Accept`, `User-Agent` and `X-Request-Id`. |
| `headers.forward_to_client` | none | Backend response headers forwarded to every client, besides `Content-Type` and `X-Request-Id`. |

Header names are exact and case-insensitive. Credentials, cookies, framing, hop-by-hop and trace headers can never
be configured to pass or be set; startup fails if a list names one.


## Aliases

An alias is a model name that resolves to a target `<backend>/<model>`: clients send the alias as `model`, and aigw
routes the request exactly as if they had named the target. Use one for a stable name you can repoint without
touching clients, or for a client that only offers fixed model names.

```yaml
aliases:
  - name: chat                      # what clients send as "model"
    target: ollama/gemma4:e2b       # <backend>/<model>, exactly as a direct request names it
  - name: gpt-4o-mini               # for a client that only offers OpenAI's model names
    target: vllm/Qwen/Qwen3-8B      # split on the first '/': backend vllm, model Qwen/Qwen3-8B
```

| Key | Default | Description |
|---|---|---|
| `aliases[].name` | (required) | The name clients send. Case-sensitive, like model IDs. It may hold `/`, but the part before the first `/` mustn't be a backend's name, so an alias never hides a backend's real model. No control characters, and no whitespace at either end. |
| `aliases[].target` | (required) | The `<backend>/<model>` it routes to. The backend must be configured; a target is always a backend's model, never another alias. |

How a model name is resolved:

1. An exact alias match comes first, so an alias wins over the default backend: with `default_backend: ollama` and an
   alias `chat`, a request for `chat` takes the alias even if Ollama lists a model called `chat`.
2. Otherwise the name is split on its first `/`, or goes to the default backend when it has none.
3. Then the same checks run for both: the client's backend restriction on the target's backend (a refused alias gets
   the same 404 as an unknown model), the backend's readiness, and whether it lists the model (or forwards ones it
   doesn't).

An alias is listed in `/v1/models` exactly when a request naming it would route for that client, first and in config
order, with its target's entry under the alias's name. Responses name the alias under `rewrite_response_model`; every
signal aigw records names the real model instead, with the alias beside it ([metrics](metrics.md#aliases),
[tracing](tracing.md#aliases)).

Startup fails when a name repeats or would hide a backend's models, when a target's backend isn't configured, when a
static model list (`discovery.enabled: false`) lacks the target, or when the backend's discovery filter leaves the
target out, unless the backend forwards models it doesn't list. Whether a discovered backend lists the target only
discovery can tell: `aigw_alias_target_available`, a WARN line and an alert rule report a missing one
([operations](operations.md#aliases)).

## Telemetry

Traces and logs are exported over OTLP. [Tracing](tracing.md) describes the spans, events and environment variables.

| Key | Default | Description |
|---|---|---|
| `telemetry.resource` | none | Extra resource attributes, e.g. `deployment.environment.name: prod`. `service.name` defaults to `aigw`. |
| `telemetry.otlp.endpoint` | none | The OTLP endpoint traces and logs share: a base URL, to which HTTP adds `/v1/traces` or `/v1/logs`. |
| `telemetry.otlp.protocol` | `http/protobuf` | `http/protobuf` or `grpc`. |
| `telemetry.otlp.headers_file` | none | A file of `key=value` headers sent with every export (lines or commas), e.g. a token. |
| `telemetry.otlp.headers_env` | none | Or an environment variable holding them, in the `OTEL_EXPORTER_OTLP_HEADERS` form. |
| `telemetry.otlp.tls` | system roots | Client TLS ([TLS](#tls)). |
| `telemetry.otlp.timeout` | `10s` | One export's timeout. |
| `telemetry.otlp.compression` | `none` | `gzip` or `none`. |
| `telemetry.<signal>.otlp.endpoint` | `telemetry.otlp` | Per-signal overrides of the shared connection: `telemetry.traces.otlp` and `telemetry.logs.otlp` take the same keys. |
| `telemetry.<signal>.otlp.protocol` | | |
| `telemetry.<signal>.otlp.headers_file` | | |
| `telemetry.<signal>.otlp.headers_env` | | |
| `telemetry.<signal>.otlp.timeout` | | |
| `telemetry.<signal>.otlp.compression` | | |
| `telemetry.traces.enabled` | on when an endpoint is set | Export traces. |
| `telemetry.traces.sampler.type` | `traceidratio` | `always_on`, `always_off`, `traceidratio`, or their `parentbased_*` forms. The default decides whatever a client's sampled flag says; `parentbased_*` follow the client. |
| `telemetry.traces.sampler.ratio` | `1.0` | The share of traces recorded by the ratio samplers. |
| `telemetry.traces.discovery` | `true` | Trace discovery polls. |
| `telemetry.traces.probes` | `false` | Trace `/healthz` and `/readyz`. |
| `telemetry.traces.metrics_scrapes` | `false` | Trace `/metrics`. |
| `telemetry.<signal>.batch.max_queue_size` | `2048` | Items waiting for export at most; more are dropped and counted. `telemetry.traces.batch` and `telemetry.logs.batch` take the same keys. |
| `telemetry.<signal>.batch.max_export_batch_size` | `512` | Items per export at most. |
| `telemetry.<signal>.batch.schedule_delay` | `5s` (traces), `1s` (logs) | The longest an item waits before its batch is sent. |
| `telemetry.<signal>.batch.export_timeout` | `30s` | One batch's export, retries included. |
| `telemetry.logs.enabled` | `false` | Export log records: GenAI events and, with `app_logs`, aigw's own lines. Needed for content capture to events. |
| `telemetry.logs.app_logs` | `false` | Also send aigw's own log lines over OTLP. They still go to stdout. |
| `telemetry.logs.details_events` | `content_only` | `content_only` emits a call's details event only when it carries content; `always` emits one for every call. |
| `telemetry.capture_content` | `NO_CONTENT` | `NO_CONTENT`, `SPAN_ONLY`, `EVENT_ONLY` or `SPAN_AND_EVENT`. The operator's decision only: nothing a client sends changes it. |
| `telemetry.capture_content_max_bytes` | `64KiB` | The cap on each content attribute; `0` for no cap. |

The batch settings have no default in the file: unset values come from `OTEL_BSP_*` (traces) or `OTEL_BLRP_*`
(logs), else from the defaults above.

## Logging

| Key | Default | Description |
|---|---|---|
| `logging.level` | `info` | `trace`, `debug`, `info`, `notice`, `warn`, `error` or `critical`. `trace` writes request and response bodies: a security relaxation. |
| `logging.format` | `json` | `json` or `text`. |
| `logging.levels` | none | Levels per component: `main`, `config`, `server`, `auth`, `gateway`, `backend`, `discovery`, `telemetry`. |
| `logging.request_line` | `true` | One INFO line per request. |
