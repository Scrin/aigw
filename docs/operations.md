# Running aigw

## The image

The image is `ghcr.io/scrin/aigw`: a static binary on distroless (`static-debian13:nonroot`), running as UID 65532,
with no shell, for `linux/amd64` and `linux/arm64`. It reads `/etc/aigw/aigw.yaml` unless `--config` or
`AIGW_CONFIG` says otherwise, and listens on `:8080`. Tags:

| Tag | Is | Use it for |
|---|---|---|
| `v<version>`, e.g. `v0.3.0` | one release, never moved | pinning exactly |
| `<major>.<minor>`, e.g. `0.3` | the newest release of that minor version | following fixes within it |
| `latest` | the newest release | trying aigw out |
| `edge` | the main branch, rebuilt on every change | testing what's next; not for production |
| `sha-<commit>` | one commit of the main branch | pinning a build of `edge` |

Each image carries an SBOM and build provenance. It has an empty `/var/lib/aigw` owned by its user, for a store's
volume: add `-v aigw-data:/var/lib/aigw` with a store ([store](store.md#sqlite)).

```sh
docker run -d --name aigw -p 8080:8080 \
  -v /srv/aigw/aigw.yaml:/etc/aigw/aigw.yaml:ro \
  -v /srv/aigw/secrets:/run/secrets:ro \
  ghcr.io/scrin/aigw:0.3
```

Check a config before deploying it: `docker run --rm -v …:/etc/aigw/aigw.yaml:ro ghcr.io/scrin/aigw:0.3 check-config`.
It doesn't open the store: whether the store opens, and which clients made in the web UI a new file holds back, show
at startup.
The licence and third-party notices are in `/usr/share/doc/aigw/`; `aigw version --notices` prints the notices.

## Backends

aigw speaks to any server with an OpenAI-compatible API under a base URL, such as Ollama
(`http://ollama.example.com:11434/v1`) or vLLM (`http://vllm.example.com:8000/v1`). It uses:

| Path, under the base URL | For | When a backend lacks it |
|---|---|---|
| `GET /models` | Discovery of the backend's models | Turn discovery off and list them (`discovery.enabled: false`, `models`), or pass any name through (`unknown_models: forward`). |
| `POST /chat/completions` | Chat, streamed or not | |
| `POST /responses` | The Responses API | Clients get the backend's own error. |
| `POST /embeddings` | Embeddings | Clients get the backend's own error. |

What to look for with a new backend:

- **Usage in streams.** aigw asks for it with `stream_options.include_usage`. A backend that ignores the field shows
  up in `aigw_stream_usage_missing_total`, and its streams have no token counts; one that rejects it needs
  `inject_stream_usage: false` on it.
- **Credentials.** A backend without authentication of its own (Ollama, for one) needs no `auth` block; put it where
  only aigw reaches it. Backends that take a bearer token (vLLM's `--api-key`, for one) get `auth.bearer`.
- **Tracing.** aigw sends `traceparent` on every request. A backend that traces and accepts it nests its spans under
  aigw's attempt span; others ignore it.
- **Restricting models.** A model a backend's filter or a client's restriction leaves out answers as one that doesn't
  exist ([configuration](configuration.md#restricting-models)), with one exception: a backend with
  `unknown_models: forward` answers a name it doesn't have itself, in its own words, while a name a restriction leaves
  out gets aigw's 404 `model_not_found`. A client of such a backend can tell the two apart by the error's body. Where
  that matters, list the backend's models instead of forwarding. `model_not_allowed` refusals in
  `aigw_request_rejections_total` show a client asking for models it may not use.

## Dashboard and alerts

[`deploy/grafana/aigw.json`](../deploy/grafana/aigw.json) is a Grafana dashboard: requests by outcome and refusal
reason, latency and time to first chunk, tokens by client and model, aliases, costs and spending limits, attempts,
retries, backends and discovery, connections, authentication, aigw's own telemetry, the web UI's streams, sessions and
refusals, and the store. Import it and pick the Prometheus data source.

[`deploy/prometheus/aigw-rules.yaml`](../deploy/prometheus/aigw-rules.yaml) holds alert rules: aigw or a backend not
ready, a backend failing its polls or its model list going stale, an alias whose target is missing, calls to a priced
backend without usage, a high error share, retries exhausted, a burst of failed credential checks, password checks
queuing, streams without usage, telemetry exports failing or dropping, errors logged, security relaxations in force,
aigw not answering scrapes (which is also how a store outage shows), a store outage, the kept live view not saved, a
client close to its spending limit, and what clients spent not saved. Thresholds are starting points. Both use only
metrics the [metrics reference](metrics.md) describes, which a test checks.

## Aliases

- **Repointing an alias** is a config change and a restart, like any other: it shows in `aigw_config_info`'s hash,
  in `aigw_alias_info` and in the startup line. Dashboards keep counting the real models, so the switch shows as
  traffic moving from one model to another under the same `aigw_alias`.
- **A target that disappears**: when a discovered backend stops listing an alias's target, requests naming the alias
  get 404 (`unknown_model`, recorded with the alias), the alias leaves `/v1/models`, `aigw_alias_target_available`
  drops to 0 and a WARN `alias target missing` is logged; a NOTICE `alias target back` follows its return. The
  `AigwAliasTargetUnavailable` rule fires after 10 minutes, unless the backend isn't ready at all, which
  `AigwBackendNotReady` covers. A mistyped target in a discovered backend shows the same way after its first poll.
- **The Responses API's `previous_response_id`** works through an alias as long as it points at the same backend.
  After repointing it to another backend, earlier response IDs aren't found there.
- **Alias names are visible** to every client that may use the target, its backend and its model, in `/v1/models`.
  The list shows the target's backend as `owned_by` under `routing.rewrite_owned_by`; error messages name only what
  the client sent.

## Costs

- **Prices aren't invoices.** A `local` cost comes from the operator's price table, frozen when the call is recorded:
  changing a price is a config change and a restart, which shows in `aigw_config_info`'s hash, and doesn't touch
  costs already recorded. A `provider` cost is what the backend said it charged. Neither covers what a provider bills
  for calls it never reported usage for: a stream cut off before its usage chunk, or a call cancelled or timed out
  while the backend was working on it (`call_failed`).
- **Currencies:** each backend's costs are in its currency (`costs.currency`, or the backend's own), and aigw never
  converts. Queries and dashboards split by the `currency` label. Clients made for OpenRouter show every cost with
  `$`, so a backend priced in euros shows its euro amounts with a dollar sign there; `usage.cost_currency` tells a
  client that reads it.
- **Internal prices:** a configured price reaches every client that may use the model, in its responses and in
  `/v1/models`. To keep prices from a client, set its `costs.responses: false`: aigw then removes every cost field
  from its responses, the backend's included, and still records the costs.
- **BYOK through OpenRouter:** the recorded cost is OpenRouter's fee plus the provider's charge
  (`cost_details.upstream_inference_cost`), the span carries the provider's part as `aigw.cost.upstream`, and the
  response passes through unchanged so clients do their own sum, as they do against OpenRouter.
- **The dashboard's "Costs" row** shows spend by client, model and alias for one currency at a time, the cost per
  call, and calls without a cost by reason. `AigwCostWithoutUsage` fires when calls to a priced backend succeed
  without reporting usage, so their cost goes unrecorded (`no_usage`). Calls that failed don't count: they're
  `call_failed`, and `AigwHighErrorRate` covers them. There's no alert on `no_price`, which a setup without prices
  would fire forever.

## Spending limits

A client's [spending limits](configuration.md#spending-limits) stop it when it has spent its allowance for the day,
week or month. They guard against runaway spending; they aren't an invoice, and can be passed by the calls running as
the limit is reached.

- **Without a store, a restart starts every client from zero.** Each restart can let a client spend up to one more full
  allowance: with 1 EUR a day and two restarts that day, up to 3 EUR. A restart is a crash, an upgrade, an orchestrator
  moving aigw, and every config change, such as a new price or another client's settings. Shorter windows lose less: a
  daily limit gives away at most a day's allowance per restart, a monthly one a month's. So prefer daily limits when
  there's no store, and configure a [store](store.md#spending) for a limit that must hold. aigw logs
  `spending limits are counted in memory: a restart resets them` at startup when that's the case.
- **Seeing one come:** `AigwClientNearSpendingLimit` fires from 80% of any of a client's limits, and the web UI's
  Clients page shows how much of each is used. When one is used up, aigw logs a NOTICE `spending limit reached` with
  the client, the window and when it resets, once per window; each refused call is then a 429 with the reason
  `spending_limit` on its log line, span and in `aigw_request_rejections_total`.
- **Letting a client go on** before the reset means raising its limit. For a client made in the web UI that applies
  from the next request. For one in the config file it takes a restart, which without a store also starts every
  client from zero.
- **Spending a limit doesn't see:** calls whose cost isn't known count as nothing.
  `aigw_client_spending_uncounted_total` says how many there are and why. With `no_price`, add a price; with
  `call_failed`, the calls failed, or the client left before the usage came, and the backend may still bill them. Keep
  the limit your provider offers on its own side as well.
- **Prices matter more with limits:** a wrong price makes a limit wrong by as much, and a price changed later doesn't
  touch what's already counted.

## TLS and the network

aigw listens on plain HTTP. Bearer tokens and Basic-auth passwords travel in every request, so put a reverse proxy
that terminates TLS in front of it (Traefik, Caddy, nginx, an ingress), and bind aigw to the network only that proxy
reaches. List the proxy in `server.trusted_proxies`, so logs and spans record clients' addresses from
`X-Forwarded-For`; a header from anyone else is ignored. Connections from aigw to backends and OTLP endpoints can use
TLS (`tls` blocks).

## The web UI behind a proxy

The web UI ([web UI](web-ui.md)) goes through the same reverse proxy as the API, at `/ui/` under the base path, or
on `ui.listen` to keep it off a public API port. Three things matter:

- **The stream mustn't be buffered.** aigw sends `X-Accel-Buffering: no`, which nginx honours, and a ping every
  `ui.stream.ping` (15 s), well inside nginx's default 60-second read timeout. Another proxy needs buffering off for
  `{ui}/api/stream`; a page whose stream is held back shows "reconnecting", and `aigw_ui_stream_ends_total{reason="slow"}`
  grows.
- **HTTP/2 to browsers.** Over HTTP/1.1 a browser opens at most six connections to one host, and each open page
  holds one for its stream.
- **`X-Forwarded-Proto: https`** from a proxy listed in `server.trusted_proxies`, so the session cookie is `Secure`.

aigw doesn't throttle failed logins. On a UI reachable from beyond a trusted network, put rate limits or a firewall
in front of it, or an authenticating proxy with `ui.auth: none` behind it.

```nginx
location /ui/ {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_http_version 1.1;   # the stream is a long response; aigw turns buffering off with X-Accel-Buffering
}
```

## Browsers and CORS

By default any origin may call aigw from a browser (`server.cors.allowed_origins: ["*"]`), as OpenAI's own API allows:
a page still needs a client's token, which it sends itself, and aigw never allows credentials. CORS headers go on the
API's routes only, never on `/metrics` or the probes.

Inference requests must have a JSON body (`Content-Type: application/json`); anything else gets a 415. A browser can
only send JSON to another origin after a preflight, which aigw answers by `allowed_origins`, so a page on an origin
that isn't listed can't make a visitor's browser call aigw at all, not even blindly with a form. With anonymous access
on, any page a person on your network visits could otherwise use the anonymous client through their browser: list
the origins that need aigw (`allowed_origins: ["https://chat.example.com"]`), or turn CORS off with `[]`.

## Probes

- `/healthz` answers 200 while the process serves, and 503 while a configured store is down.
- `/readyz` answers 200 when ready by `server.readiness` (by default, once one backend's models are known) and 503
  otherwise, during shutdown, and while a configured store is down. `aigw_ready` shows the same.

Both are unauthenticated and reveal nothing else. While a configured store is down, `/metrics` answers 503 as well,
and only the web UI stays reachable ([store](store.md#what-configuring-a-store-means)): give the liveness probe a
few failures' grace (for example `periodSeconds: 10`, `failureThreshold: 3`), so a blip doesn't restart aigw.

## The store

With a store configured ([store](store.md)), aigw needs it to run, so it needs the same care as aigw: a volume that
outlives the container, one aigw per SQLite file (one replica, `strategy: Recreate`), no network filesystem, and
backups. aigw copies an SQLite store before migrating it, so an upgrade can be undone by putting the copy back.

With `store.clients`, the store holds API clients' credential hashes and the audit of who changed them: give its
volume and backups the access control you give the config file. A web UI `admin` can create API credentials that
work at once: give the role on purpose, to few people, with generated passwords, and watch
`aigw_ui_actions_total` and the `ui action` NOTICE lines.

The store also keeps what clients spent, so their limits hold across restarts. `AigwSpendingNotSaved` fires when that
hasn't been saved for 5 minutes: limits still hold while aigw runs, but a restart would forget what wasn't saved.

## Shutdown

On SIGTERM or SIGINT aigw stops accepting connections, turns `/readyz` to 503, and lets requests finish for
`server.shutdown_grace` (30 s). Requests still running then are cancelled (their backends stop generating), counted
in `aigw_shutdown_cut_requests_total`, and recorded with the outcome `shutdown`. Queued spans and log records are
sent before the process exits. A separate `/metrics` listener stays up until the API has drained. With a store, the
live view's last save, what clients spent and the kept sessions are written once the server has stopped, and then the
store is closed; a store that's down by then loses them, with a WARN, or an ERROR for what clients spent, as their
limits then start from less than they used.

## Secrets

- Client and `/metrics` credentials exist only as hashes: `aigw token` makes a token and its hash, `aigw hash` hashes a
  password read from stdin (never from an argument, so it can't land in shell history). Clients made in the web UI
  are stored only as hashes too; their tokens and passwords are shown in the browser until saved, never again.
- Backend credentials, fixed header values and OTLP headers are read from files or environment variables at startup,
  never written in the config. A missing one stops startup.
- Nothing secret is logged at any level, or put on spans or events.

## Security relaxations

These weaken security; each is off by default, has to be set by name, is logged at WARN at startup, and shows as 1 in
`aigw_config_relaxed_security`, so an alert can watch for them:

| Setting | Relaxation |
|---|---|
| `metrics_auth_none` | `metrics.auth: none` leaves `/metrics` open. |
| `anonymous_access` | `auth.anonymous` serves requests without credentials as a named client. |
| `insecure_skip_verify` | A backend's TLS certificate isn't verified. |
| `otlp_insecure_skip_verify` | The OTLP endpoint's TLS certificate isn't verified: its headers, and any captured content, go to a server nobody checked. |
| `content_capture` | Prompts and responses go to the telemetry backends. |
| `trace_logging` | `logging.level: trace` (or a component at trace) writes request and response bodies to the log. |
| `ui_auth_none` | `ui.auth: none` leaves the web UI open to anyone who reaches it ([web UI](web-ui.md#without-auth)). |
| `ui_insecure_cookie` | `ui.auth.session.secure_cookie: never`: the web UI's session cookie travels over plain HTTP too. |

## Content capture and personal data

With content capture on, aigw records whatever users send and receive, which often includes personal data, in the
telemetry backends (Tempo, Loki), capped per attribute. Users aren't asked, and their client software can't opt out:
the decision is the operator's. Tell your users, and give the telemetry backends the retention and access control
that data needs.

With a store, aigw keeps personal data on disk too: recent requests' client addresses and user agents (`store.live`, at
most `store.live.max_age`; `store.live.client_details: false` leaves them out), UI user names, admins' addresses in the
audit (`store.clients.audit_max_age`), whatever admins type into descriptions and labels, and what each client spent a
day (`store.spending`, some five weeks at most), which says something of a person when a client is one person's. [What
the store holds](store.md#what-the-store-holds) lists it.

## Logs

One JSON line per event on stdout (`logging.format: text` for people), with `level`, `component`, a short stable `msg`,
and `trace_id`/`span_id` when the line belongs to a recorded trace. Levels: TRACE (every step, and bodies), DEBUG (each
unit of work), INFO (one line per request), NOTICE (starts, stops, config loaded, backends coming up or going down, web
UI logins and logouts, admins' actions, a spending limit reached, the store opened or back), WARN (failures aigw carries
on from), ERROR, CRITICAL.
