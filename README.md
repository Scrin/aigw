# aigw

aigw is a self-hosted AI gateway: one OpenAI-compatible API in front of self-hosted backends such as Ollama and vLLM.
Point any OpenAI-compatible client at it with a single token; it routes each request by the model's prefix, adds the
backend's own credentials, and measures and traces everything that passes through.

```
client ── Authorization: Bearer <token> ──► aigw ──► ollama  (model "ollama/gemma4:e2b" → "gemma4:e2b")
           model: "ollama/gemma4:e2b"           └──► vllm    (model "vllm/Qwen/Qwen3-8B" → "Qwen/Qwen3-8B")
```

- **One API, many backends.** `/v1/chat/completions` (streaming or not), `/v1/responses`, `/v1/embeddings` and
  `/v1/models`, routed by `<backend>/<model>`. Each backend's models are discovered from its own `/v1/models`, with an
  optional filter, and listed under its prefix. Aliases give a model a stable name, or the name a client insists on,
  while every metric and span still names the real model.
- **Clients and credentials.** Named clients with bearer tokens or Basic auth, each optionally limited to some
  backends and models, by allowlist or blocklist; a model a client may not use answers as one that doesn't exist.
  Backends get their own bearer or Basic credentials, TLS settings and extra headers.
- **Everything measured.** Every request, decision, failure and background task has a Prometheus metric at
  `/metrics`, token counts included, under OpenTelemetry's GenAI metric names.
- **Costs, as OpenRouter reports them.** Each call's cost, from prices you set per backend (in its own currency) or
  from the backend's own report, goes into the response's `usage.cost` and onto the span, the log line and the
  metrics, so clients that show OpenRouter's costs show aigw's.
- **Spending limits.** A client can be limited to an amount of money a day, a week and a month, each resetting by
  itself. A limit can hold several currencies as one allowance (1 EUR or 1.20 USD, or part of each), so it works across
  backends that bill differently ([how](docs/configuration.md#spending-limits)).
- **Traced end to end.** OTLP traces (HTTP or gRPC) to Tempo or any collector, following the GenAI conventions. A
  client's W3C trace context is continued and passed to the backend, and every response carries its trace ID.
  Prompts and responses can be captured, by the operator's decision only.
- **A live web UI.** Requests in flight and just finished, tokens, rates, latency, costs, backends and clients, as
  they happen, over one stream per page; with its own users (read-only viewers, and admins who can manage clients
  with a store), off by default ([web UI](docs/web-ui.md)).
- **Stateless unless you want state.** No database by default. An optional store (SQLite) keeps the web UI's view and
  logins and what clients spent across restarts, and lets admins add, change and revoke clients in the web UI without a
  restart, with an audit of every change; with a store, aigw runs only while it works ([store](docs/store.md)).
- **Configurable, with sane defaults.** A ten-line config works and is secure; nearly every limit, timeout, retry and
  switch can be changed, per backend or per client where it makes sense.
- **Room to grow.** The core doesn't depend on any one API: Anthropic-compatible clients and backends, with
  translation between APIs, can be added without changing it.

## Quick start

Make a client token and a `/metrics` token, and write the config:

```sh
docker run --rm ghcr.io/scrin/aigw:0.4 token   # twice: once for the client, once for /metrics
```

```yaml
# /srv/aigw/aigw.yaml
clients:
  - name: laptop-agent
    bearer_token_hashes: ["sha256:…"]
metrics:
  auth:
    bearer_token_hashes: ["sha256:…"]
backends:
  - name: ollama
    apis:
      openai: { base_url: "http://ollama.example.com:11434/v1" }
```

```sh
docker run -d -p 8080:8080 -v /srv/aigw/aigw.yaml:/etc/aigw/aigw.yaml:ro ghcr.io/scrin/aigw:0.4
curl -H "Authorization: Bearer aigw_…" http://localhost:8080/v1/models
```

Then point a client at `http://localhost:8080/v1` with the token, and pick a model such as `ollama/gemma4:e2b`. Put a
TLS-terminating reverse proxy in front before exposing it ([operations](docs/operations.md)).

To watch it live, add a UI user and open `http://localhost:8080/ui/` ([web UI](docs/web-ui.md)):

```yaml
ui:
  enabled: true
  auth:
    users: [{ name: you, basic: { username: you, password_hash: "$argon2id$…" } }]   # from `aigw hash`
```

## Observability

`/metrics` has a metric for everything aigw does, under its own credential; [`deploy/`](deploy) has a Grafana
dashboard and Prometheus alert rules built on them. Set an OTLP endpoint (`telemetry.otlp.endpoint` or
`OTEL_EXPORTER_OTLP_ENDPOINT`) and every request is traced: a SERVER span, the GenAI call, and one span per attempt
at the backend. The [metrics](docs/metrics.md) and [tracing](docs/tracing.md) references describe them.

## Documentation

[`docs/`](docs/README.md) has the configuration reference, the metrics reference, tracing and content capture,
operations, the web UI, the store, and how aigw is built. [`CHANGELOG.md`](CHANGELOG.md) has what each release changed.

## Licence

aigw is free software: you can redistribute it and/or modify it under the terms of the GNU General Public License as
published by the Free Software Foundation, either version 3 of the License, or (at your option) any later version
(SPDX: `GPL-3.0-or-later`). It is distributed in the hope that it will be useful, but without any warranty; without
even the implied warranty of merchantability or fitness for a particular purpose. See [`LICENSE`](LICENSE) for the
full text.

It is built with Go and Go modules under their own permissive licences. Their licence and notice files are collected
into `internal/notices/third-party-notices.txt`: the binary prints it with `aigw version --notices`, and the image
carries it in `/usr/share/doc/aigw/` beside the licence.
