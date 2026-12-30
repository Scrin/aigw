# aigw

A self-hosted AI gateway in Go: one OpenAI-compatible API in front of self-hosted backends, routed by model prefix
(`<backend>/<model>`), with every request measured (Prometheus) and traced (OTLP, GenAI conventions). See README.md.

## Commands

```sh
go build ./...
go test -race -shuffle=on ./...
golangci-lint run            # v2; config in .golangci.yml
golangci-lint fmt            # gofumpt + goimports
go tool govulncheck ./...
go tool -modfile=tools/go.mod actionlint   # after editing .github/workflows
go run ./internal/tools/notices   # after changing dependencies; a test checks the file is current

cd web && npm ci             # the web UI; Node's version is in web/.nvmrc
npm run check                # eslint, prettier --check, tsc, notices current
npm test                     # vitest
npm run notices              # after changing the web UI's dependencies
npm run build                # into internal/webui/dist, for go build -tags embed
go test -tags embed ./internal/webui ./internal/webapi ./internal/server ./cmd/aigw   # from the root, after the build
```

CI (.github/workflows/ci.yml) runs the same commands. Images are built in CI, always with the web UI.

## Layout

- `cmd/aigw`: the CLI, one file per subcommand (`serve`, `check-config`, `token`, `hash`, `version`); the only place
  API modules and store drivers are wired in.
- `internal/config`: YAML schema, defaults, strict decoding, validation, merged per-backend and per-client settings,
  the effective-settings report, the credential-hash parsers auth uses too (`hashes.go`), so a hash the config or
  the web UI takes is always one auth can check, `Access`: what a client may use, its backends and its model
  patterns, and the spending limits with `Amounts.Used`: how much of one is used.
- `internal/gateway`: the API-neutral core: the pipeline from authentication to the backend call, retries, relay and
  instrumentation.
- `internal/api`: the API-neutral types and the interfaces API modules implement; `internal/api/openai` is the OpenAI
  module.
- `internal/sse`: SSE event framing, shared by API modules.
- `internal/auth`: credential checks (SHA-256 tokens, argon2id passwords), the verification cache, anonymous access.
- `internal/router`: model ID or alias → route under the client's `Access` and the backend's filter, the model list a
  client sees (`Visible`), the watch on aliases' targets.
- `internal/cost`: a call's cost from its usage and the configured price, else the backend's own cost.
- `internal/spend`: the ledger of what clients spend, by day and currency in `limits.time_zone`, in memory; with
  `store.spending`, loaded before aigw listens and saved behind.
- `internal/backend`: the outbound client per backend, secrets, discovery, the model registry.
- `internal/observe`: the observer interfaces the core reports through, and the fixed label value sets.
- `internal/metrics`: every metric, in one catalogue the docs are checked against.
- `internal/telemetry`: settings from config and `OTEL_*`, the tracer, sampler, propagation, OTLP export of spans and
  log records with aigw's own batching, GenAI names, app logs over OTLP.
- `internal/server`: listeners, routes under the base path, middleware (SERVER span, trace headers, HTTP metrics,
  client address, the client's scheme), probes, `/metrics`, the web UI's mount and root redirect, the refusals while a
  configured store is down, graceful shutdown.
- `internal/live`: the web UI's live view: the hub the core reports to (through `observe.Tee` and `observe.Calls`),
  keeping requests in flight and just finished, totals, history slots, rates and internals, and turning changes into
  frames of server-sent events, encoded once for every stream; with `store.live`, it saves its view behind and
  restores it at startup, logging only outside its lock. Its golden files in `testdata` are real events, which the
  web UI's tests load.
- `internal/webapi`: the web UI's HTTP API under its mount: login, logout, the session, the stream, sessions in
  memory (kept across a clean restart with `store.sessions`), admins' actions behind the roles' permissions table,
  and the checks that keep other sites out (same-origin JSON writes, no Basic challenge, without auth only aigw's own
  names).
- `internal/webui`: serves the web UI's build, embedded with `-tags embed`, with `<base href>` written into its page;
  without the tag there's no UI and no need for Node. It also embeds the web packages' notices.
- `web`: the web UI, a Vite project with React, TypeScript, Tailwind and React Router.
- `internal/store`: the optional store's interfaces, record types, opening it through a driver (instrumented, so no
  provider measures itself), and its health check, whose state the gateway and server ask per request.
  `internal/store/sqlite` is the SQLite provider; `internal/store/sqlstore` what SQL providers share (the migration
  runner, a dialect); `internal/store/memory` an in-memory provider for tests; `internal/store/storetest` the
  conformance suite and a wrapper that makes a store fail on demand.
- `internal/clients`: the client directory: the file's clients and those made in the web UI (`store.clients`), merged
  and validated into an immutable `config.ClientSet` the gateway reads; admins' edits, one at a time, written to the
  store with their audit entry before they're published to auth, the metrics and the live view.
- `internal/logging`: levels (TRACE to CRITICAL, with NOTICE), component loggers.
- `internal/clock`: real and manual clocks.
- `internal/notices`, `internal/tools/notices`: the third-party notices the binary embeds and the tool that writes them.
- `internal/testutil`: a scriptable fake OpenAI-compatible backend (HTTP or TLS) and metric readers for tests.
- `tools/`: a separate module for actionlint, whose yaml/v4 conflicts with the OTLP gRPC exporters' dependencies.
- `deploy/`: the full example config, the Grafana dashboard and Prometheus alert rules.
- `docs/`: configuration, metrics, tracing, operations, the web UI, the store, architecture.

## Conventions

- Generic product: no names, hosts or labels from any real deployment in code, docs, tests or examples. Use
  `example.com` hosts.
- Stdlib first. No AGPL dependencies; every dependency under a GPL-3.0-compatible licence.
- `gateway`, `router`, `backend`, `auth` and `api` never import an API module, nor the web UI's `live`, `webapi` or
  `webui`, nor `internal/store`, `internal/clients` or `internal/spend`; a test checks the imports.
- Whether a client may use a backend or a model is decided through `config.Access` alone (resolution, model lists,
  the web UI's preview, metrics' zero series, the settings report). A model a restriction leaves out answers as a
  missing one, so nothing a client sees tells the two apart; only the recorded reason does.
- How much of a spending limit is used is `config.Amounts.Used` alone (refusals, metrics, the web UI). Amounts are
  stored, never percentages, and aigw never converts currencies. What a client gets when refused names no amounts.
- The store is optional: without `store.driver`, aigw opens nothing and writes nothing. With one, aigw runs only while
  it works (refusing everything but the web UI while it's down). A store provider passes `storetest.Run`; migrations
  are numbered, append-only, and a version means the same schema in every provider; store drivers are wired in
  `cmd/aigw` only.
- Logic takes time from `internal/clock`, never `time.Now()`, so TTLs, intervals and retry waits are testable.
  Measuring latency is the exception.
- Config decoding is strict (`KnownFields`). Custom `UnmarshalYAML` methods use the
  `func(unmarshal func(any) error) error` signature; yaml.v3's `*yaml.Node` form drops strictness for nested fields.
- No unexplained constants: every limit, timeout, interval, size and switch is a setting whose default is defined once
  in `internal/config` and documented with its reason. A new setting gets its docs row and a test of its effect.
- Everything that happens has a metric: every unit of work, decision, failure and resource level. Labels take values
  from fixed sets (`internal/observe`), created at zero at startup where the config bounds them. The core reports
  through observer interfaces and never imports Prometheus. Every metric and label value has a row in
  `docs/metrics.md`. A new code path adds its metric in the same change.
- A unit of work gets a span with a short, stable name. aigw's attributes go under `aigw.*`; GenAI and HTTP ones
  follow their conventions. Spans carry no secrets, and content only when the call's capture mode says so. Log calls
  on traced paths pass their context.
- Code logs through its component's logger, never `slog.Default` in a package. TRACE every step (and bodies); DEBUG
  each unit of work; INFO what a person wants to know; NOTICE significant normal events; WARN a failure aigw carries
  on from; ERROR a function stopped working; CRITICAL aigw can't run. A message is a short, stable event name; details
  go in attributes. Never log secrets.
- Tests run without network or Docker: `httptest` with the `internal/testutil` fakes.
- `cmd/aigw/exercise_test.go` runs aigw through a scenario suite and fails if a documented metric, or a value of a
  fixed label set, was never touched: a new metric or outcome needs a scenario there.
- Error and report text says what failed and what to change, in plain words. British spelling in comments and
  user-facing text.
- A change to the live view's wire format updates its golden files (`go test ./internal/live -update`),
  `web/src/api/types.ts` and the views that show it, in the same change.
- The web UI renders text that comes from requests (model names, user agents, client names) as text only, never as
  HTML, and makes no links from it.
- Node's version in `web/.nvmrc` and the Dockerfile's Node image move together. npm packages are pinned exactly,
  install no scripts, and must be under a licence compatible with GPL-3.0 (`npm run check` fails otherwise).
