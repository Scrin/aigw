# Changelog

What each release of aigw changed. Versions follow [semantic versioning](https://semver.org/); before 1.0, a minor
version may change configuration or metrics, and its entry here says how.

## 0.1.0 (2026-12-08)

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
