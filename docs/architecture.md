# How aigw is built

aigw separates *what is being asked* (an inference call: who, which model, streaming or not, how many tokens it used)
from *how it's spelled on the wire* (an API: OpenAI's today, others such as Anthropic's later). An API-neutral core
handles every request; API modules know the wire formats.

```
                       ┌──────────────────────────────── aigw ────────────────────────────────┐
 OpenAI clients ──────►│ inbound API ─► gateway core (API-neutral) ──► outbound API           │──► OpenAI-compatible backends
 (agents, SDKs, curl)  │  openai          auth → route → access → path      openai            │    (Ollama, vLLM, …)
 [other APIs' clients]►│  [others]                                           [others]         │──► [backends of other APIs]
                       │                                                                      │
                       │ path: straight through when the backend speaks the client's API,     │
                       │       otherwise through a translator                                 │
                       │ observe: spans, GenAI events, GenAI + gateway metrics, log line      │
                       │ discovery loop → model registry      /metrics  /healthz  /readyz     │
                       └─────────────────┬────────────────────────────────────────────────────┘
                                         └── OTLP (http/protobuf | grpc) ──► Tempo, Loki, a collector
```

## The packages

| Package | Role |
|---|---|
| `cmd/aigw` | The CLI, and the only place API modules are wired in. |
| `internal/server` | Listeners, routes under the base path, per-request middleware (SERVER span, trace headers, HTTP metrics, client address), probes, `/metrics`, the refusals while a configured store is down, graceful shutdown. |
| `internal/gateway` | The core: authentication, routing, access, path choice, the call with retries, relay, and every metric, span and log line of a call. |
| `internal/api` | The API-neutral types (`Request`, `Usage`, `Observation`, `Content`, typed errors) and the interfaces a module implements. |
| `internal/api/openai` | The OpenAI module. |
| `internal/sse` | Server-sent events, shared by every streaming API. |
| `internal/auth` | Credential checks; the API decides where credentials are, `auth` checks them. |
| `internal/cost` | A call's cost from its usage and the configured price, else the backend's own cost; API-neutral. |
| `internal/spend` | The ledger of what clients spend, by day and currency, in memory; with `store.spending`, loaded at startup and saved behind. |
| `internal/router` | Model ID or alias → backend and backend model, with the client's restriction; the watch on aliases' targets. |
| `internal/backend` | The outbound client per backend, secrets, discovery and the model registry. |
| `internal/observe` | The observer interfaces the core reports through, and the fixed label value sets. |
| `internal/metrics` | The Prometheus implementation of the observers. |
| `internal/telemetry` | Settings, the tracer, sampler, propagation, OTLP export with its own batching, GenAI events. |
| `internal/live` | The web UI's live view: requests in flight and just finished, totals, history slots, rates and internals, kept in memory from the core's reports (a `Tee` beside the metrics, and the per-request `observe.Calls`), and turned into frames of server-sent events encoded once for every stream. |
| `internal/webapi` | The web UI's HTTP API: logging in and out, sessions (kept across a clean restart with `store.sessions`), the stream, admins' actions behind the roles' permissions table, and the checks that keep other sites out. |
| `internal/webui` | The web UI's build, embedded with `-tags embed`, served with `<base href>` written into its page. |
| `internal/store` | The store's interfaces, its record types, opening it through a driver, and its health check. |
| `internal/store/sqlite` | The SQLite store. |
| `internal/store/sqlstore` | What SQL stores share: the migration runner, and a small dialect. |
| `internal/store/memory`, `internal/store/storetest` | An in-memory store for tests, and the conformance suite every store passes. |
| `internal/clients` | The client directory: the config file's clients and those made in the web UI, merged and validated into the set in force, and admins' edits, each written to the store with its audit entry before it's published. |

A test keeps the boundary: `gateway`, `router`, `backend`, `auth` and `api` import no API module, no Prometheus,
nothing of the web UI, nothing of the store, and neither the client directory nor the ledger of what clients spend.

## The web UI's live view

With `ui.enabled`, everything the core reports goes through `observe.Tee` to the metrics and to `internal/live`'s
hub, and the gateway tells the hub each inference request's steps through `observe.Calls` (started, routed, attempt,
retrying, responding, chunk, usage, finished or rejected). A chunk is an atomic add; every other step takes the hub's
lock briefly. A broadcaster turns what changed into a frame at most every `ui.stream.interval`, and once a slot adds
the stats; each frame is encoded once and handed to every stream's queue, and a stream whose queue is full is
dropped rather than waited for. A new stream gets a snapshot taken at the same point in that sequence, so it misses
nothing and gets nothing twice. The UI being off costs nothing: no hub, no tee, and the tracker is a no-op.

## The store

A store is optional ([store](store.md)). `internal/store` defines what every provider implements (`Driver` opens a
store; `Store` reports what it is, answers pings and closes, and gives `Live`, which keeps the web UI's live view per
instance, `Sessions`, which keeps its sessions over a clean restart, `Clients`, which keeps the clients made in the web
UI, each change written with its audit entry, and the audit, and `Spending`, which keeps what clients spent) and does
what they share: `Open` picks the driver, opens the store, takes its lock and migrates it within `store.timeout`,
counting and tracing every step, so no provider measures itself; `Health` pings it every `store.ping_interval` and says
whether it's up. Consumers use the interfaces and never see SQL.

The core doesn't know the store. The gateway and the server are given one function, the store's state, which they
ask per request: while it says the store is down, the gateway refuses API requests before authentication, and the
server refuses `/metrics`, unknown paths and API preflights and fails both probes. The web UI's routes don't ask, so
it stays reachable to show what's wrong; only its actions that need the store (admins' changes, exports, the audit)
are refused while it's down.

What the store only keeps and gives back (the live view's requests, totals and slots; the sessions) is a versioned
document its consumer encodes, beside the few columns the store sorts and prunes by, so a provider knows nothing of
the UI's wire format. The hub saves behind, every `store.live.flush_interval`, taking only a copy under its lock, and
never logs while holding it: a log line can travel back to it through OTLP and the tee.

Clients made in the web UI go through `internal/clients`. It holds the set in force as one immutable value: the
gateway reads it per request (a request keeps the settings it started with), and every change swaps it whole and
tells auth (identity tables swapped atomically, the changed clients' cached password checks dropped), the metrics
(series made for a new client, deleted with a deleted one) and the live view. The core imports neither the store nor
the directory.

What clients spend is counted in `internal/spend`, which the gateway sees as a small interface: is a limit used up,
charge this, this one's cost isn't known. The ledger holds an amount per client, day and currency; weeks and months are
sums of days, so nothing resets on a timer, and a limit changed at any moment applies to what was really spent. How much
of a limit is used is one function, `config.Amounts.Used`, which the gateway's refusals, the metrics and the web UI all
go through. With a store, absolute day totals are saved behind, so a save repeated after a failure can't count twice.

Adding a provider takes a config block, a package that implements `Driver` (on `sqlstore` if it speaks SQL), its
migration files, one line in `cmd/aigw`'s list of drivers, rows in the docs, and `storetest.Run` passing. Migrations
are numbered and append-only, and a version means the same schema in every provider.

## A request's way through

For `POST /v1/chat/completions`:

1. The server's middleware starts the SERVER span (continuing a client's `traceparent`; the operator's sampler
   decides whether it's recorded), sets the trace headers, and records the HTTP metrics when the request ends. While
   a configured store is down, the gateway refuses here, before authentication: 503 `store_unavailable` with
   `Retry-After`.
2. The inbound side finds the credential (OpenAI: the `Authorization` header) and `auth` checks it. The gateway then
   takes the client's settings from the set in force (`internal/clients`), which the request keeps to its end, and
   refuses a client an admin deleted or disabled meanwhile (`aigw_auth_superseded_total`).
3. The inbound side parses the body into an `api.Request`: the model as the client named it, streaming, whether
   the client asked for usage, the parameters for the span, and the module's own representation, opaque to the core.
   The fields aigw reads must be written exactly as the API names them: a case variant (`"Stream"` beside
   `"stream"`) is refused, because aigw and the backend could each read a different one.
4. The router looks the model up among the aliases (one whose target the client may not use is invisible to it),
   else splits it on its first `/` (a default backend takes names without one), and checks, in order: the backend
   exists and the client may use it (one 404 for both), its first discovery succeeded (else 503), it serves the model
   (lists it, or forwards names it doesn't list that its filter lets through; else 404), and the client's model
   restriction lets it through (else the same 404). A refused model thus answers as a missing one, the 503 of a
   backend not yet ready included; only the reason recorded differs. The client's restriction is one value,
   `config.Access`, through which the router, the model list, the web UI's preview, the metrics' zero series and
   `check-config` all decide.
   From here on the request is recorded under the model it resolved to, with the alias beside it: aliases are
   resolved before any API module is involved, so modules know nothing of them and every API gets them.
5. The path: straight through when the backend speaks the client's API; else through a translator from the client's API
   to one the backend speaks; else a clear error. Then the client's spending limit, unless the model is priced at 0: 403
   when the limit has no amount in the backend's currency, 429 when it's used up.
6. The outbound side prepares the upstream body: the backend's model name, and for OpenAI streams
   `stream_options.include_usage`.
7. The core starts the GenAI CLIENT span for the logical call, then makes attempts, each with its own HTTP CLIENT
   span and the backend's credentials and trace context. Failures that may be retried are, with backoff, while
   nothing has reached the client.
8. The outbound side's observer reads the backend's response, in the backend's API: usage, the cost the backend
   reported if any, finish reasons, IDs, and the output when capturing content. As soon as the usage is known, the
   core decides the call's cost (`internal/cost`: the configured price, else the backend's cost) and hands it to the
   presenter. A translator, if any, converts what the backend sent into the client's API; then the inbound side's
   presenter shapes it for the client (the model's name, usage the client didn't ask for held back, the cost in the
   usage object). Streams go event by event, flushed after each.
9. The core ends the spans, records the GenAI, cost and request metrics through the observers, adds the cost to what
   the client spent, captures content if the call's mode says so, and writes the request's log line.

Observation reads the backend's side, before anything is translated, so a translated call is measured exactly as a
direct one, in the backend's terms.

## An API module

A module implements `api.Module`: its name, an `Inbound` and an `Outbound`.

- **Inbound**, how clients speak the API to aigw: the endpoints it serves (inference, model list, one model, or
  unsupported), where credentials are, parsing a request, rendering aigw's own errors and the model list, and a
  presenter per call.
- **Outbound**, how aigw speaks it to a backend: the provider name for telemetry, the upstream paths, the model
  list's path and parser (for discovery), preparing the upstream body, converting a request's content into the GenAI
  conventions' structure, an observer per call, and the API's own span attributes.

Each module converts usage into the conventions' meaning, input including cached tokens and output including
reasoning tokens, so the core and the metrics never see an API's own counting.

## Translators

A translator converts between two APIs: it reads the client's raw body and writes a request body in the backend's
API, naming the backend API's endpoint, which that API's module then parses as its own; it converts whole response
bodies and stream events back. Modules' representations stay private to them. The registry holds translators by
pair; the core picks one only when the backend doesn't speak the client's API.

The test suite has a made-up second API and a translator from it to OpenAI's, run through the core, so the core
can't quietly become OpenAI-shaped.

## Adding an API

To add, say, Anthropic's Messages API:

1. A module `internal/api/anthropic`: inbound (`POST /v1/messages`, the model list in Anthropic's shape,
   credentials from `x-api-key` or `Authorization: Bearer`, errors in Anthropic's shape) and outbound (`/v1/messages`
   upstream, usage normalised: input = `input_tokens` + cache reads + cache writes, provider `anthropic`).
2. Its name in `config.KnownAPIs`, so backends can list it under `apis:`; an auth kind for `x-api-key` backends.
3. Translators in `internal/translate` for the pairs wanted, e.g. Anthropic Messages to OpenAI Chat Completions.
4. Wire them in `cmd/aigw`.

The core, the metrics, the spans and the logs need no change.

## Discovery and readiness

Each backend's model list is polled on its interval, through the first API it speaks that aigw has a module for, and
filtered by its include and exclude patterns, which its state keeps, so a forwarded name is checked against them too.
The model list a client gets is the router's `Visible`: its aliases, then each backend's listed models, as its
restriction allows; the web UI's preview of a draft restriction lists through the same function. The registry
publishes each backend's state as an immutable snapshot,
so requests read it without locks. A failed poll keeps the last good list routing and marks the backend down. A
backend with a static model list is ready from the start. Readiness (`/readyz`, `aigw_ready`) follows
`server.readiness`. After every poll, the router's alias watch re-evaluates the aliases on that backend: it sets
`aigw_alias_target_available`, logs a target going missing or coming back, and tells the poll's span how many
targets are missing.
