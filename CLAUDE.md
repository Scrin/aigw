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
```

CI (.github/workflows/ci.yml) runs the same commands. Images are built in CI.

## Layout

- `cmd/aigw`: the CLI, one file per subcommand (`serve`, `check-config`, `token`, `hash`, `version`); the only place
  API modules are wired in.
- `internal/config`: YAML schema, defaults, strict decoding, validation, merged per-backend and per-client settings,
  the effective-settings report.
- `internal/gateway`: the API-neutral core: the pipeline from authentication to the backend call, retries, relay and
  instrumentation.
- `internal/api`: the API-neutral types and the interfaces API modules implement; `internal/api/openai` is the OpenAI
  module.
- `internal/sse`: SSE event framing, shared by API modules.
- `internal/auth`: credential checks (SHA-256 tokens, argon2id passwords), the verification cache, anonymous access.
- `internal/router`: model ID or alias → route, client backend restrictions, the watch on aliases' targets.
- `internal/cost`: a call's cost from its usage and the configured price, else the backend's own cost.
- `internal/backend`: the outbound client per backend, secrets, discovery, the model registry.
- `internal/observe`: the observer interfaces the core reports through, and the fixed label value sets.
- `internal/metrics`: every metric, in one catalogue the docs are checked against.
- `internal/telemetry`: settings from config and `OTEL_*`, the tracer, sampler, propagation, OTLP export of spans and
  log records with aigw's own batching, GenAI names, app logs over OTLP.
- `internal/server`: listeners, routes under the base path, middleware (SERVER span, trace headers, HTTP metrics,
  client address), probes, `/metrics`, graceful shutdown.
- `internal/logging`: levels (TRACE to CRITICAL, with NOTICE), component loggers.
- `internal/clock`: real and manual clocks.
- `internal/notices`, `internal/tools/notices`: the third-party notices the binary embeds and the tool that writes them.
- `internal/testutil`: a scriptable fake OpenAI-compatible backend (HTTP or TLS) and metric readers for tests.
- `tools/`: a separate module for actionlint, whose yaml/v4 conflicts with the OTLP gRPC exporters' dependencies.
- `deploy/`: the full example config, the Grafana dashboard and Prometheus alert rules.
- `docs/`: configuration, metrics, tracing, operations, architecture.

## Conventions

- Generic product: no names, hosts or labels from any real deployment in code, docs, tests or examples. Use
  `example.com` hosts.
- Stdlib first. No AGPL dependencies; every dependency under a GPL-3.0-compatible licence.
- `gateway`, `router`, `backend` and `auth` never import an API module; a test checks the imports.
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
