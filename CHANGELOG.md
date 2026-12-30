# Changelog

What each release of aigw changed. Versions follow [semantic versioning](https://semver.org/); before 1.0, a minor
version may change configuration or metrics, and its entry here says how.

## 0.5.0

Spending limits: a client can be limited to an amount of money a day, a week and a month, each resetting by itself.
Configs without limits behave as before. With a store, the upgrade migrates it, and it now keeps what each client
spends, as below.

### Spending limits

- **Clients' limits** (`clients[].limits.spending.daily`, `.weekly`, `.monthly`, in the file or for clients made in the
  web UI): amounts by currency, each all of one allowance. With `{ EUR: 1, USD: 1.2 }`, 0.50 EUR spent is 50%, and
  leaves 0.50 EUR or 0.60 USD. aigw never converts currencies. Limits reset at midnight, on Monday and on the 1st, in
  `limits.time_zone` ([configuration](docs/configuration.md#spending-limits)).
- **A used-up limit** gets 429 `insufficient_quota` with `Retry-After` and `X-Should-Retry: false`, and a message with
  the time of the reset but no amounts. A backend that bills in a currency the limit has no amount in gets 403
  `spending_currency`. Models priced at 0 are never refused. Running calls are never cut, so a limit can be passed by
  what's running as it's reached.
- **Without a store, a restart resets spending limits:** aigw counts in memory, and every client starts again from zero
  after a crash, an upgrade or a config change. With a store, what clients spent is kept (`store.spending`, on by
  default with a store), and limits hold across restarts.
- **Calls whose cost isn't known count as nothing** against a limit, and are counted in
  `aigw_client_spending_uncounted_total` and beside the limit in the web UI: price every model a limited client may
  use. `aigw check-config` lists a limited client's backends without prices, and those its limit refuses for their
  currency.
- **The web UI:** the Clients page shows how much of each limit is used and when it resets; admins edit the limits of
  the clients made in the UI, in force from the next request. The admin API takes `limits` on `POST` and `PATCH
  clients`, and `GET clients` also answers `currencies` and `time_zone`. The audit records a limit's old and new
  amounts, and export writes the `limits` block.

### Store

- Schema version 5 adds what clients spent and the limits of clients made in the web UI. The store is copied to
  `<path>.before-v5` before the migration: going back to 0.4.0 means putting that copy back, and removing `limits` and
  `store.spending` from the config.
- **With a store configured, what each client spends is now kept in it**, by day and currency, for some five weeks at
  most, whether or not it has a limit. `store.spending.enabled: false` keeps nothing.
- **Fixed: a read of the store that failed part of the way passed for a complete one.** After a disk error or a read past
  `store.timeout`, aigw could start with some of the clients made in the web UI missing, or without some of their tokens
  (their credentials were refused), show a shorter audit or live view, or lose kept sessions. Such a read now fails like
  any other: aigw doesn't start without all its clients, and sessions stay in the store.

### Settings

- New: `clients[].limits.spending.daily`, `.weekly` and `.monthly`, `limits.time_zone` (UTC), `store.spending.enabled`
  (on with a store), `store.spending.flush_interval` (1s).

### Metrics and logs

- New: `aigw_client_spending_ratio`, `aigw_client_spending_uncounted_total` and `aigw_spending_unsaved_clients`; the
  refusal reasons `spending_limit` and `spending_currency`; the store operations `spending_load`, `spending_save` and
  `spending_clear`; `aigw.spending.window` on a refused request's span. A NOTICE `spending limit reached` when a client
  uses one up.
- New alert rules: `AigwClientNearSpendingLimit` (80% of a limit used) and `AigwSpendingNotSaved`. The dashboard's Costs
  row shows how much of each limit is used, and the calls limits can't count.
- **Changed: a call that fails or is cancelled before the backend reports usage or a cost is `call_failed`**, a new
  value of `aigw_cost_decisions_total`'s `decision`, `aigw.cost.missing` on spans and events, and `cost_missing` on the
  request line. It was `no_usage` with a price and `no_price` without one; those two now count only calls that
  succeeded, or failed after their usage.
- `aigw_cost_decisions_total{decision="no_usage"}` exists at zero for every model with a price, so `increase()` sees a
  model's first call without usage.
- **Update a copy of the `AigwCostWithoutUsage` alert rule together with aigw.** The shipped rule no longer subtracts
  failed calls: `increase()` extrapolates each series on its own, so equal counts could leave a small remainder, and
  the alert fired when calls had only failed. The old rule against this version still subtracts the failures, which
  `no_usage` no longer includes, and so misses real calls without usage.

## 0.4.0

Model restrictions: a backend can serve only some of the models it lists, and a client can be restricted to some of
the models it could use, each with an allowlist, a blocklist or both. A model a restriction leaves out doesn't exist
for whoever it binds. Configs without restrictions behave as before; one with a backend filter on a forwarding or
static backend may refuse or route differently, as the settings below say.

### Restricting models

- **Clients' models** (`clients[].models.include` and `exclude`, in the file or for clients made in the web UI):
  `<backend>/<model>` patterns, the backend part a name or a glob (`*/llama*`), the model part matched as
  `discovery.include` matches. A model the restriction leaves out isn't in `/v1/models`; calling or looking it up gets
  the same 404 `model_not_found` as a model no backend has, and a 503 like any other name while its backend's first
  discovery hasn't succeeded; an alias to it is invisible. An allowlist covers every backend the client may use. A
  pattern for a backend the client's `backends` leave out is kept, and applies once the backend is allowed again.
- **Backends' filters hold everywhere:** `discovery.include` and `exclude` now bound the names a backend with
  `unknown_models: forward` forwards, and must agree with a static model list.
- **Fail closed:** a pattern without a backend part, an invalid glob, a backend part naming no configured backend,
  `models` with no patterns and an `include` with none are refused; a client made in the web UI that no longer passes
  (a backend it names removed from the file) is held back.
- **The web UI:** the Clients page shows each client's patterns, a pattern for a backend the client may not use struck
  through as inactive; admins edit those of the clients made in the UI, with a preview of the models a draft leaves
  and a warning on a pattern that matches none, as a misspelt model's name does. The Backends page shows each
  backend's filter. The admin API takes `models` on `POST` and `PATCH clients`, and `POST clients/preview-models`
  answers what a draft leaves, changing nothing. Export writes the `models` block.

### Store

- Schema version 4 adds the clients' model patterns; clients kept before it have none. The store is copied to
  `<path>.before-v4` before the migration: going back to 0.3.0 means putting that copy back.

### Settings

- New: `clients[].models.include`, `clients[].models.exclude`, `store.clients.max_model_patterns` (100).
  `store.clients.max_description` also bounds a model pattern's length.
- Changed: a backend with `unknown_models: forward` no longer forwards a name its `discovery.include`/`exclude` leave
  out (`unknown_model`, 404), and an alias targeting such a name fails `check-config`. A static model list
  (`discovery.enabled: false`) holding a model `include`/`exclude` leave out, and `discovery.include` with no entries
  (`[]`, or every entry commented out), which allowed every model, fail `check-config`.

### Metrics and logs

- `aigw_request_rejections_total`'s `reason` gains `model_not_allowed` (a client's restriction; `unknown_model` stays
  the reason for a backend's filter), and so do `error.type` on the SERVER span and the request line's `outcome`.
  `aigw_ui_actions_total`'s `action` gains `models_preview`.
- A client's zero series for an alias exist only if it may use the alias's target, its model as well as its backend:
  an alias a client's restriction hides gets none, as one on a backend it may not use already didn't.

### Known limitations

- On a backend with `unknown_models: forward`, a name the backend doesn't have is forwarded and answered by the
  backend, in its own words, while a name a restriction leaves out gets aigw's 404: a client of that backend can tell
  the two apart. List the backend's models where that matters.
- Only clients' restrictions can be edited in the web UI; backends, their filters included, and aliases stay in the
  config file.

## 0.3.0

An optional store, where aigw can keep state across restarts: the web UI's live view and logins, and clients that
admins make in the web UI, in force without a restart. Without `store.driver` nothing changes: aigw stays stateless,
and no existing setting or metric changes. The one stricter check refuses only configs that couldn't start before:
a password hash auth can't read now fails `check-config`, not just `serve`.

### The store

- **Optional:** `store.driver: sqlite` with `store.sqlite.path`; none by default.
- **Fail fast and loud:** with a store configured, aigw runs only while it works. A store that can't be opened stops
  aigw at startup. While running, a health check every `store.ping_interval` (5 s) writes a heartbeat; one that fails,
  or doesn't answer within `store.ping_timeout` (5 s), marks the store down, and then aigw refuses every API request
  (503, `store_unavailable`, with `Retry-After`), `/metrics`, unknown paths and API preflights, and fails `/readyz`
  (whatever `server.readiness` says) and `/healthz`. The web UI stays reachable and shows why. Requests already
  running finish; the next successful check lifts every refusal, with no restart.
- **SQLite:** pure Go (no cgo), WAL with `synchronous=FULL`, the file created with mode 0600, one aigw per file (a
  second stops at once), refused on a filesystem without WAL. An existing store is copied to
  `<path>.before-v<N>` before a migration, and a store newer than aigw knows is refused, naming the release that
  migrated it.
- **The image** has an empty `/var/lib/aigw` owned by aigw's user, for a volume.
- **Behind interfaces:** `internal/store` defines what a store provider implements, with a conformance suite every
  provider passes, so others (PostgreSQL) can follow.

### The web UI across restarts

- **The live view kept** (`store.live.enabled`): the recent requests, every total and the history are saved behind
  every `store.live.flush_interval` (5 s), in one transaction, and restored before aigw listens, with request IDs
  carrying on. Totals say since when they count; a restart's banner says they were kept; charts leave the downtime
  blank. What the config no longer has is dropped at startup, and a changed `ui.history.resolution` drops the old
  history. Saves never hold up the gateway; one that fails keeps what's waiting, up to `ui.recent_requests`.
  Finished requests are kept at most `store.live.max_age` (7 days); `store.live.client_details: false` keeps client
  addresses and user agents out of the store. Prometheus's counters still start from zero, as counters do.
- **Logins kept** (`store.sessions.enabled`, off by default): sessions are written at a clean shutdown as hashes and
  taken out of the store at startup, so a logged-out session can never come back; a session whose user was removed,
  or whose role, password or tokens changed, is dropped. Turning it off deletes the kept sessions.

### Clients from the web UI

- **The admin role** (`ui.auth.users[].role: admin`): everything a viewer sees, plus managing clients, reading their
  audit, and resetting the live view's totals and history. Roles map to permissions in one table. `ui.auth: none`
  never grants it. Scripts can act with a UI user's token.
- **Clients made in the web UI** (`store.clients.enabled`): kept in the store and in force from the next request,
  without a restart. The config file's clients stay, read-only in the UI; names, token hashes and Basic usernames are
  unique across both, and the file may have no clients. A store client that no longer fits the file is held back
  (refused), never repaired. A client has a description, an enabled switch, its backends, a body limit up to
  `server.max_request_body`, usage in streams, whether it sees costs, up to `store.clients.max_tokens` tokens and a
  Basic password. Credentials are typed, generated (as `aigw token` makes them) or given as hashes, read with the parser
  authentication uses, so one it couldn't check is refused; only hashes are stored; disabling, revoking and deleting
  apply from the next request, cached passwords included, and a client whose credentials auth can't read is left out on
  its own, never keeping older credentials in force. Edits name the revision they read. Moving a client between the file
  and the store works both ways without a gap; Export gives a store client's YAML, never a config-file client's hashes.
- **The audit:** every change, every export and every admin's refused change, with who, how, from where and what
  changed (never a credential), kept for `store.clients.audit_max_age` (a year), shown to admins; plus a NOTICE line
  per action, which is also all a viewer's refused attempt leaves.
- **Reset:** admins can reset the live view's totals, history and finished requests, here and in the store; every
  open page gets a fresh snapshot.

### Building

- Built with Go 1.27.5 and golang.org/x/net v0.64.0, which fix GO-2026-7037, GO-2026-7038, GO-2026-7039,
  GO-2026-7049, GO-2026-7051 and GO-2026-7052 (in net/http and its HTTP/2 support, mime/multipart and encoding/json)
  that 0.2.0's build has: worth upgrading for, with or without a store.

### Settings

- New: `store.driver`, `store.timeout`, `store.ping_interval`, `store.ping_timeout`, `store.sqlite.path`,
  `store.sqlite.busy_timeout`, `store.live.enabled`, `store.live.instance`, `store.live.flush_interval`,
  `store.live.max_age`, `store.live.client_details`, `store.sessions.enabled`, `store.clients.enabled`,
  `store.clients.max_clients`, `store.clients.max_tokens`, `store.clients.max_description`,
  `store.clients.audit_max_age`, `telemetry.traces.store`; `logging.levels` takes `store`;
  `ui.auth.users[].role` takes `admin`. With `store.clients`, `clients` may be empty.
- Changed: a password hash in the config (clients, `metrics.auth`, UI users) is read with the parser authentication
  uses, so one shaped like an argon2id hash but unreadable (a parameter of 0, a part missing, base64 that doesn't
  decode) fails `check-config`, where before only `serve` refused it.

### Metrics, logs and alerts

- New: `aigw_store_info`, `aigw_store_schema_version`, `aigw_store_size_bytes`, `aigw_store_operations_total`,
  `aigw_store_operation_duration_seconds`, `aigw_store_outages_total`, `aigw_store_down_seconds_total`,
  `aigw_store_refused_total` (the labelled ones only with a store, the rest at 0 without one);
  `aigw_ui_persist_pending`, `aigw_ui_persist_dropped_total`, `aigw_ui_persist_last_save_timestamp_seconds`,
  `aigw_ui_restored_total`, `aigw_ui_actions_total`, `aigw_clients`, `aigw_clients_held_back`,
  `aigw_auth_superseded_total`. `aigw_auth_attempts_total`'s `result` gains `disabled`,
  `aigw_auth_cache_evictions_total`'s `reason` gains `changed`, `aigw_ui_stream_events_total`'s `event` gains `clients`,
  and `aigw_log_messages_total`'s `component` gains `store`. A client deleted in the web UI takes its series with it.
- New alert rules: `AigwDown` (aigw's scrape failing; set its job name), `AigwStoreOutage` and
  `AigwLiveViewNotSaved`. The dashboard gets a
  Store row. The web UI's Status page gets a Store panel, and a banner while the store is down.

### Known limitations

- SQLite is the only store, so one aigw per store. The store's interfaces and conformance suite are there for others
  (PostgreSQL) to follow.
- Only clients can be managed in the web UI; backends, aliases and every other setting stay in the config file, and
  the file's clients are read-only in the UI.

## 0.2.0

A web UI: a live, read-only view of what aigw is doing, served from the binary, with its own users. It's off by
default, so an upgrade changes nothing until `ui.enabled` is set; no existing setting or metric changes.

### The web UI

- **Live:** requests in flight with their phase, attempts, retries and chunks so far, and the last
  `ui.recent_requests` (1000) finished with outcome, time to first chunk, duration, tokens, cost and trace ID;
  totals since startup for the gateway and by backend, client, model and alias; rates over 10 s, 1 min and 5 min;
  p50, p95 and p99 latency; charts over `ui.history.window` (15 min); backends, aliases, readiness, and aigw's
  internals. No prompts or outputs, whatever the capture mode.
- **Pages:** overview, requests (filters, search by trace ID, a drawer with everything known), backends, clients,
  models and aliases, status, and settings (the effective settings, as `check-config` prints them).
- **One stream per page:** server-sent events, a snapshot then every change, at most every `ui.stream.interval`
  (100 ms), encoded once for every page; a page that falls behind is cut off and reconnects, never waited for; at
  most `ui.stream.max_streams`; streams end as shutdown begins. `X-Accel-Buffering: no` for nginx.
- **Trace links:** `ui.links.trace`, a URL template into your trace viewer.
- **Where:** `/ui/` under the base path, or `ui.listen` for a listener of its own. A browser opening the API
  listener's root is sent there; API clients still get the 404.

### Its users

- UI users in `ui.auth.users`, separate from the API's clients, with argon2id passwords (`aigw hash`) and, for
  scripts, tokens (`aigw token`). Every user is a `viewer`; write access will come with a role given on purpose.
- A login page and sessions in memory, in an `HttpOnly`, `SameSite=Strict` cookie, `Secure` over HTTPS as a trusted
  proxy says; they end at logout, when idle (8 h), after a lifetime (a week), or at a cap (1000). A restart logs
  everyone out. aigw doesn't throttle failed logins: strong passwords, and rate limits or a firewall in front of a
  public UI, are the operator's.
- Other sites are kept out: no CORS on the UI, writes only as same-origin JSON, no Basic challenge, a strict CSP,
  and with `ui.auth: none` (a security relaxation) only aigw's own host names.

### Measured

- `aigw_ui_sessions`, `aigw_ui_session_ends_total`, `aigw_ui_refused_total`, `aigw_ui_streams`,
  `aigw_ui_streams_refused_total`, `aigw_ui_stream_ends_total`, `aigw_ui_stream_events_total`,
  `aigw_ui_stream_bytes_total`, `aigw_ui_frame_duration_seconds`, `aigw_ui_recent_requests`; the `ui` realm in
  `aigw_auth_attempts_total`; the relaxations `ui_auth_none` and `ui_insecure_cookie`; the logging component `ui`;
  `telemetry.traces.ui`. The dashboard has a Web UI row.

### Building

- The image builds the UI in a Node stage and embeds it. A binary built without `-tags embed` has no UI, needs no
  Node, and refuses to start with `ui.enabled`. `aigw version --notices` adds the UI's packages in a build that has
  them.

## 0.1.0

The first release: a self-hosted, OpenAI-compatible AI gateway in front of self-hosted and hosted backends, with
every request measured and traced.

### API and routing

- `POST /v1/chat/completions` (streamed or not), `POST /v1/responses` (streamed or not), `POST /v1/embeddings`,
  `GET /v1/models` and `GET /v1/models/{id}`, all under an optional base path.
- Routing by `<backend>/<model>`, a default backend for names without a prefix, and **aliases**: model names that
  resolve to a `<backend>/<model>`, for stable names or clients that only offer fixed ones. Every signal records the
  real model, with the alias beside it.
- The response's `model` is rewritten to the name the client asked for, and `owned_by` in the model list to the
  backend, both switchable.
- Usage in streams is asked of the backend for every stream, and passed on only to clients that asked for it.
- CORS for browser clients: preflights answered on every API route, any origin by default, restrictable.

### Backends

- Any server with an OpenAI-compatible API under a base URL: Ollama, vLLM, OpenRouter and the like.
- Models discovered from each backend's `/v1/models` on an interval, with include and exclude patterns. The last
  good list keeps routing while polls fail. Alternatively, a static model list, and optionally forwarding of models
  a backend doesn't list.
- Bearer or Basic credentials per backend, read from files or environment variables (never inline), plus TLS
  settings (CA, client certificate, server name), extra headers, a proxy, connection pool limits and timeouts
  (connect, request, stream idle).
- Retries on connection failures and on 429, 502, 503 and 504 (configurable), with backoff and full jitter, honouring
  `Retry-After`, and never once anything has reached the client.

### Clients

- Named clients with bearer tokens (checked by SHA-256) and/or Basic auth (argon2id, with a verification cache and
  a bound on concurrent checks). `aigw token` and `aigw hash` make the config lines.
- Per client: the backends it may use (others look exactly like unknown ones), its body limit, its stream usage, its
  content capture, and whether it sees costs.
- Anonymous access as an explicit opt-in, reported as a security relaxation.

### Costs

- Each call's cost, from prices configured per backend (per million tokens, in the backend's own currency), else from
  the cost the backend reports itself, as OpenRouter does.
- Returned in OpenRouter's shape (`usage.cost`, with `usage.cost_currency`), so clients that show OpenRouter's costs
  show aigw's. The model list carries OpenRouter-style `pricing`.
- Recorded on the GenAI span and events, in the request log line and in the metrics. A per-client switch keeps
  costs and prices from a client. Currencies are never converted.

### Observability

- **Metrics** for everything aigw does, at `/metrics`, behind their own credential, optionally on a separate
  listener:
  - GenAI metrics under OpenTelemetry's GenAI semantic conventions (v0.1.0);
  - aigw's own `aigw_*` metrics, with label values from fixed sets and series that start at zero;
  - native histograms on request.
- **Traces** over OTLP (HTTP or gRPC): a SERVER span, the GenAI CLIENT span for the logical call, and an HTTP CLIENT
  span per attempt.
  - W3C Trace Context and Baggage continued and passed to backends, and the trace ID returned on every response
    (`X-Trace-Id`, `traceresponse`).
  - The operator's sampler decides what's recorded.
  - Discovery polls, probes and scrapes can be traced too.
- **Content capture** (prompts and responses) by the operator's decision only: on spans, in GenAI events (as OTLP
  log records), or both. Precedence is per client, then per backend, then global, with a size cap.
- **Logs:** structured JSON or text, TRACE to CRITICAL with NOTICE, per-component levels, one line per request, and
  aigw's own lines over OTLP on request.
- **Deployment files:** a Grafana dashboard and Prometheus alert rules in `deploy/`.

### Running it

- A distroless, non-root image for `linux/amd64` and `linux/arm64` at `ghcr.io/scrin/aigw`, with an SBOM and
  provenance.
- `aigw check-config` validates a config and prints every effective setting and where it came from. Decoding is
  strict: an unknown key stops startup.
- Readiness by any backend, all backends or always; graceful shutdown with a grace period.

### Limits

- Limits on what a client or a backend can make aigw hold:
  - request bodies per client;
  - responses that aren't streamed (`max_response_body`);
  - a deadline for a request's body and for each write to a client;
  - a bounded queue of password checks, past which a flood gets a 503.
- Inference requests must have a JSON body, so pages on origins CORS doesn't allow can't call aigw through a
  visitor's browser.
- HTTP methods outside the standard nine are recorded as `_OTHER`. Fields aigw reads must be written exactly, and
  credentials are refused in backend and OTLP URLs.

### Known limitations

- Only the OpenAI API, inbound and outbound. The core is ready for an Anthropic-compatible API and for translation
  between APIs, which aren't in this release.
- The Responses API's stored-response routes (`GET`/`DELETE /v1/responses/{id}` and the like) answer 404 with an
  explanation. `previous_response_id` works, because the model routes to the same backend.
- Tested live against Ollama and OpenRouter. vLLM has been tested against fakes and its documented API only.
- The GenAI semantic conventions are still in Development. Cost attributes are aigw's own (`aigw.cost.*`) until the
  proposed `gen_ai.usage.cost.*` conventions are released.
- Not yet: rate limits and token quotas, OpenRouter's generation endpoint, and config changes without a restart.
