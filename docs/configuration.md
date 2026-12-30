# Configuration reference

aigw reads one YAML file: the one `--config` names, else the one `$AIGW_CONFIG` names, else `/etc/aigw/aigw.yaml`.
[`deploy/aigw.example.yaml`](../deploy/aigw.example.yaml) shows every key.

- **Strict.** A key the schema doesn't know, a wrong type, or a contradiction stops startup with a message naming the
  key and what to change. `aigw check-config` runs the same checks without serving, including reading every secret,
  and prints every effective setting with where its value came from. It doesn't open the store: whether the store
  opens, and which clients made in the web UI a new file holds back, show at startup ([store](store.md)).
- **Sane defaults.** Every setting has one; the smallest working config is below.
- **Overrides where they belong.** Settings about one backend or one client can be set on it and override the global
  value; an unset override inherits.
- **Secrets are never inline.** Client and `/metrics` credentials are stored as hashes (`aigw token`, `aigw hash`);
  backend credentials and fixed header values are read from a file or an environment variable at startup.
- **Restart to apply.** The file is read once at startup. Clients made in the web UI, kept in the store, apply at
  once ([store](store.md#clients)).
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
| `server.request_body_timeout` | `5m` | How long a client may take to send its request body, before and after authentication; past it, the request fails and its connection closes. Without it, a request that announces a body and never sends it holds its connection for good. 5 minutes carries a full `max_request_body` of 32 MiB over a 1 Mbit/s link. |
| `server.write_timeout` | `2m` | How long one write to a client may take: a client that stops reading is cut off and its call recorded as `cancelled`, instead of pinning the call and its buffers. Each write of a stream gets the whole timeout, so long streams aren't cut; it matches `timeouts.stream_idle`. |
| `server.idle_timeout` | `2m` | How long an idle keep-alive connection stays open. |
| `server.shutdown_grace` | `30s` | How long requests may finish after a shutdown starts; requests still running then are cancelled and counted. |
| `server.trusted_proxies` | none | Addresses or CIDR ranges whose `X-Forwarded-For` sets a request's client address. Others' headers are ignored. |
| `server.paths.healthz` | `/healthz` | The liveness probe: 200 while the process serves; 503 while a configured store is down ([store](#store)). Unauthenticated. |
| `server.paths.readyz` | `/readyz` | The readiness probe: 200 when ready by `server.readiness`, else 503, as during shutdown and while a configured store is down ([store](#store)). Unauthenticated. |
| `server.readiness` | `any_backend` | When aigw is ready: `any_backend` (one backend's models are known), `all_backends`, or `always`. Never during shutdown, and never while a configured store is down, whatever the rule. |
| `server.trace_headers.traceresponse` | `true` | Return `traceresponse: 00-<trace-id>-<span-id>-<flags>` on every traced response. |
| `server.trace_headers.x_trace_id` | `true` | Return `X-Trace-Id: <trace-id>` on every traced response. |
| `server.cors.allowed_origins` | `["*"]` | The origins whose pages may call the API from a browser: `*` for any, or origins such as `https://chat.example.com`. An empty list turns CORS off. Preflights (`OPTIONS`) are answered without credentials; responses never allow credentials, as clients send their token themselves. |
| `server.cors.allowed_headers` | the preflight's | The request headers browsers may send. Without a list, aigw allows the headers a preflight asks for (`Authorization` must be named, not wildcarded). |
| `server.cors.max_age` | `10m` | How long browsers may cache a preflight's answer. |

## Clients and authentication

A client is a name and one or both credentials. The name labels metrics, spans and log lines. With
`store.clients.enabled`, admins can also make clients in the web UI ([store](store.md#clients)), and `clients` may then
be empty.

| Key | Default | Description |
|---|---|---|
| `clients[].name` | (required) | Letters, digits, `.`, `_` or `-`. |
| `clients[].bearer_token_hashes` | none | Hashes of the tokens the client sends as `Authorization: Bearer <token>`, from `aigw token`. Several allow rotation with overlap. |
| `clients[].basic.username` | none | The client's Basic-auth username, unique across clients. |
| `clients[].basic.password_hash` | none | The argon2id hash of its password, from `aigw hash`. |
| `clients[].backends` | every backend | The backends the client may use. A request for any other gets the same 404 as an unknown backend, and aliases of other backends are invisible to the client. An empty list is an error, and so is the key with no entries (all commented out, say), which YAML would otherwise read as no restriction at all. |
| `clients[].models.include` | every model | `<backend>/<model>` patterns: the client may use only the models that match one ([restricting models](#restricting-models)). Within `backends`: it never adds a backend. The key with no entries is an error. |
| `clients[].models.exclude` | none | `<backend>/<model>` patterns: the client may never use the models that match one. |
| `clients[].capture_content` | inherit | Content capture for this client's calls; wins over the backend's and the global setting ([tracing](tracing.md#content-capture)). |
| `clients[].max_request_body` | `server.max_request_body` | This client's body limit. |
| `clients[].streaming.forward_usage` | `streaming.forward_usage` | This client's usage chunks. |
| `clients[].limits.spending.daily` | no limit | What the client may spend a day: amounts by currency, e.g. `{ EUR: 1, USD: 1.2 }`, each of them all of the same allowance ([spending limits](#spending-limits)). |
| `clients[].limits.spending.weekly` | no limit | The same for a week, from Monday. |
| `clients[].limits.spending.monthly` | no limit | The same for a calendar month. Any of the three can be set together; each is counted on its own, and one used up is enough to refuse a call. |
| `limits.time_zone` | `UTC` | Whose midnight days, weeks and months begin at: an IANA name such as `Europe/Paris`. UTC by default, so a limit resets at the same moment wherever aigw runs. |
| `auth.realm` | `aigw` | The realm in `WWW-Authenticate` on 401s. |
| `auth.cache.ttl` | `5m` | How long a successful Basic-auth check is remembered, so the next request doesn't pay for argon2id. `0` turns the cache off. |
| `auth.cache.max_entries` | `10000` | The cache's size; the least recently used entry goes first. |
| `auth.password_check_concurrency` | `0` (the CPUs aigw may use) | How many argon2id checks run at once, each in each realm (API, `/metrics` and the web UI). A check holds argon2id's memory while it runs, 19 MiB with `aigw hash`'s parameters, so this bounds what a flood of attempts can use: 4 checks at once are under 80 MiB a realm. `0` takes `GOMAXPROCS`, the CPUs aigw may use, which follows a container's CPU limit. |
| `auth.password_check_queue` | `64` | How many checks may wait for a slot, per realm. One more is turned away at once with a 503 and `Retry-After` (`result="busy"`), instead of queuing without bound. With a check taking some 50 ms, 64 waiting keep a login's wait under a second on four cores. A flood still delays Basic-auth clients whose credentials aren't cached; bearer tokens never wait, so they suit automated clients. |
| `auth.anonymous.client` | off | A client in `clients` that requests without any credentials act as. Requests with wrong credentials still get 401. A security relaxation: logged at startup and shown in `aigw_config_relaxed_security`. |

Bearer tokens are high-entropy, so they're checked by SHA-256; Basic-auth passwords may not be, so they're checked
by argon2id, with OWASP's recommended parameters. Comparisons are constant-time, and a missing user takes as long
as a wrong password.

### Restricting models

A backend can serve only some of the models it lists (`backends[].discovery.include` and `exclude`), and a client can
be restricted to some of the models it could use (`clients[].models.include` and `exclude`). Either can be an
allowlist, a blocklist, or both: a model must match an include pattern, when there are any, and no exclude pattern.

**A model a restriction leaves out doesn't exist for whoever it binds.** It isn't in `/v1/models`; naming it, in a
call or `GET /v1/models/{id}`, gets the same 404 `model_not_found` as a model no backend has; and an alias to it is
invisible, answering as a name no alias has. Only the operator sees the difference: the refusal's reason is
`model_not_allowed` for a client's restriction ([metrics](metrics.md#requests-and-routing), `error.type` on the span,
the log line's `outcome`), and `unknown_model` for a backend's, which defines what exists.

```yaml
backends:
  - name: ollama
    apis: { openai: { base_url: "http://ollama.example.com:11434/v1" } }
    discovery:
      include: [model-a, model-b, model-c]           # the backend serves these of what it lists
clients:
  - name: ci
    bearer_token_hashes: ["sha256:…"]
    models:
      exclude: [ollama/model-c, ollama/model-d]     # and this client none of these
```

`ci` sees `ollama/model-a` and `ollama/model-b`; `ollama/model-c`, `ollama/model-d` and `ollama/model-e` (which
doesn't exist) all get the same 404. A client without `models` sees all three of A, B and C.

A client's pattern is `<backend>/<model>`, split on its first `/`: the backend part is a backend's name, or a glob
such as `*` for every backend; the model part is a glob matched against the model as the backend knows it, as
`discovery.include` matches (`*` doesn't cross a `/` inside a model ID, except at the end: `openrouter/openai/*`
covers `openrouter/openai/gpt-4o`). Patterns match the name a request resolves to: an unprefixed name sent to the
default backend as `<default>/<model>`, an alias as its target.

- **An allowlist covers every backend the client may use.** With `backends: [ollama, vllm]` and
  `include: [ollama/gemma*]`, the client gets the `gemma` models on `ollama` and nothing on `vllm`, unless a pattern
  such as `vllm/*` lets it in.
- **A pattern for a backend the client's `backends` leave out is accepted** and does nothing until the backend is
  allowed again, so a backend can be taken away for a while without losing the restriction. The web UI shows such a
  pattern as inactive.
- **What startup refuses:** a pattern without a backend part (`gemma*`: write `*/gemma*`), an invalid glob, a backend
  part that names no configured backend (a typo in a blocklist would otherwise block nothing), `models` with no
  patterns, and `include` with none, which would allow every model. A client made in the web UI that no longer passes
  these, after a backend it names was removed from the file, is held back ([store](store.md#clients)).
- **A refused model answers as a missing one, readiness included:** before a backend's first discovery succeeds, every
  name on it gets 503, a blocked one too.
- **A backend's filter holds in every mode:** a backend that forwards models it doesn't list
  (`unknown_models: forward`) forwards only names its filter lets through, and a static list (`discovery.enabled:
  false`) mustn't hold a model its filter leaves out. On a forwarding backend there's one difference a client can
  see: a name the backend doesn't have is forwarded and answered by the backend, in its own words, while a name a
  restriction leaves out gets aigw's 404.

The web UI shows a backend's filter on its Backends page and a client's patterns on the Clients page, where admins
also edit those of the clients made in the UI, with a preview of the models a draft leaves ([web UI](web-ui.md)).

### Spending limits

A client can be limited to an amount of money a day, a week and a month. Calls are refused once a limit is used up,
until it resets by itself: at midnight, on Monday, or on the 1st, in `limits.time_zone`.

```yaml
clients:
  - name: ci
    bearer_token_hashes: ["sha256:…"]
    limits:
      spending:
        daily:   { EUR: 1, USD: 1.2 }
        monthly: { EUR: 20, USD: 24 }

limits:
  time_zone: Europe/Paris
```

**Each amount is all of one allowance**, in the currency a backend bills in ([costs](#costs)): `ci` may spend 1 EUR a
day, or 1.20 USD, or part of one and the rest of the other. What's used is each currency's spending as a part of its
amount, added up:

| Spent today | Used | Left, in either currency |
|---|---|---|
| 0.50 EUR | 50% | 0.50 EUR or 0.60 USD |
| 0.50 EUR and 0.30 USD | 50% + 25% = 75% | 0.25 EUR or 0.30 USD |
| 0.50 EUR and 0.60 USD | 100% | nothing, until the reset |

aigw never converts currencies: the limit's own amounts say what one is worth against the other, for this limit only.

**Without a store, a restart resets spending limits.** aigw counts spending in memory, so after any restart (a
crash, an upgrade, a config change) every client starts again from zero, and can spend up to its full limit once
more in the same day, week or month. A daily limit is often good enough that way: it still stops a runaway client.
If a limit must hold across restarts, configure a [store](store.md#spending).

- **What a client gets when its limit is used up:** 429 with the type and code `insufficient_quota`, as OpenAI answers
  for a used-up quota, and a message with the time of the reset, but no amounts, which `costs.responses: false` may be
  hiding from it. `Retry-After` has the seconds until then, and `X-Should-Retry: false` tells OpenAI's SDKs not to
  try again by themselves. The recorded reason is `spending_limit`. `/v1/models` still answers.
- **A backend that bills in a currency the limit has no amount in** can't be counted against it, so the client's calls
  to it are refused: 403 `spending_currency`. That holds for each window on its own: a currency missing from
  `monthly` alone is refused too. `aigw check-config` lists these backends.
- **Free models are never refused.** One whose configured price is 0 throughout can be used with the limit used up,
  whatever its backend's currency.
- **Running calls are never cut, so a limit can be passed.** A call goes ahead while any of the limit is left, and
  counts when it ends, on that day. The calls running as the limit is reached come on top: the use then reads 104%,
  say. The excess isn't carried over to the next day, week or month.
- **A call whose cost aigw doesn't know counts as nothing** ([when that is](#costs)): a model without a price on a
  backend that reports no cost, or a stream the client left before its usage came, which the backend usually bills
  anyway. So price every model a limited client may use (`aigw check-config` lists its backends without prices), and
  watch `aigw_client_spending_uncounted_total`; the web UI shows the number of such calls beside the limit. **A limit
  guards against runaway spending by clients you trust;** one that means to get around it can.
- **Changing a limit** keeps what was spent: raising 1 EUR to 2 turns 100% into 50%. With a store, a limit given to
  a client in the middle of a month counts the month so far, since every client's spending is kept, limited or not.
  A client made in the web UI gets its new limit from the next request ([store](store.md#clients)); one in this file
  with the restart.
- **The anonymous client** can have a limit, shared by everyone who uses it.
- **What startup refuses:** an amount that isn't a finite number above 0 (to stop a client from using a backend, leave
  it out of `backends`), a currency that isn't three capital letters, `limits`, `spending` or a window with no
  entries, which would mean no limit, an unknown time zone, and a limit with `costs.enabled: false`, which would leave
  nothing to count.

`aigw check-config` says whether spending survives a restart (`limits.effective.spending_counted`) and, for each
limited client, which of its backends' calls are refused for their currency
(`clients[ci].effective.limits.spending.refused_backends`) and which have no prices (`…unpriced_backends`). What's used
shows on the web UI's Clients page and in `aigw_client_spending_ratio` ([metrics](metrics.md#spending-limits)).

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
| `metrics.buckets.cost` | 0.00001 to 10 | Buckets for the cost per call, in the cost's currency: a hundredth of a cent to ten units, a decade apart. One set serves every currency, so a currency with much smaller units (yen, say) wants its own buckets here. |

Metrics can't be switched off: they are the complete record of what aigw does ([metrics](metrics.md)).

## Web UI

A live view of what aigw is doing, served from the binary, with its own users ([web UI](web-ui.md)): viewers who
change nothing, and admins who can also manage clients made in the UI. Off by default.

| Key | Default | Description |
|---|---|---|
| `ui.enabled` | `false` | Serve the web UI. The image has it; a binary built without `-tags embed` refuses to start with it on. |
| `ui.path` | `/ui` | Where the UI is served: under `server.base_path` on the API listener, or as it is on `ui.listen`. Not `/`, not ending in `/`, and on the API listener clear of `/v1`, the probes and `/metrics`. |
| `ui.listen` | the API listener | A listener of the UI's own, e.g. `127.0.0.1:9100`, to keep it off a publicly reachable API port. The base path doesn't apply there, and its root redirects to the UI. |
| `ui.root_redirect` | `true` | A browser that opens the API listener's root (`server.base_path` + `/`) is sent to the UI with a temporary redirect (307); anything else there, such as an API client, curl or a probe, gets the same 404 as before. Only when the UI is on the API listener: with `ui.listen`, the API listener's root is the 404 for everyone. |
| `ui.allowed_hosts` | none | Only with `auth: none`: host names the UI answers besides IP addresses, `localhost` and names without a dot, so a page someone opens can't reach it by a name of its own (DNS rebinding). `*` answers every name. With users it's an error: logging in is what keeps other sites out. |
| `ui.auth` | (required with `ui.enabled`) | `users` below, or `none` to leave the UI open to anyone who reaches it: a security relaxation (`ui_auth_none`). UI users are their own realm: an API client's token doesn't open the UI, nor a UI password the API. |
| `ui.auth.users[].name` | (required) | Letters, digits, `.`, `_` or `-`. It names the user in logs and spans. |
| `ui.auth.users[].basic.username` | none | The username to log in with, unique among UI users. |
| `ui.auth.users[].basic.password_hash` | none | The argon2id hash of the password, from `aigw hash`. People choose these, and aigw doesn't throttle failed logins: choose strong passwords (a token from `aigw token` makes a good one), and put rate limits or a firewall in front of a UI served publicly. |
| `ui.auth.users[].bearer_token_hashes` | none | Hashes of tokens a script sends as `Authorization: Bearer <token>` to the UI's API, from `aigw token`. A user needs a password, a token, or both. |
| `ui.auth.users[].role` | `viewer` | What the user may do. A `viewer` sees everything and changes nothing. An `admin` may also make, change and delete clients (with `store.clients`), read their audit, and reset the live view's totals, history and finished requests. An admin can create API credentials, so give the role on purpose, to few people, with generated passwords. `ui.auth: none` never grants it. |
| `ui.auth.session.idle_timeout` | `8h` | A login ends after this long unused, so a working day needs one. An open page keeps it in use. |
| `ui.auth.session.max_lifetime` | `168h` | A login ends after this long whatever its use (a week), which bounds how long a stolen cookie works. |
| `ui.auth.session.max_sessions` | `1000` | The most logins at once, far above any team's open browsers; past it the one used longest ago ends. It bounds the memory logins take. Sessions live in memory: a restart logs everyone out, unless `store.sessions` keeps them across a clean restart. |
| `ui.auth.session.secure_cookie` | `auto` | When the session cookie is `Secure` (and named `__Secure-aigw_ui_session`): `auto` when the client reached aigw over HTTPS, as a TLS connection or a proxy in `server.trusted_proxies` says in `X-Forwarded-Proto`; `always`; or `never`, a security relaxation (`ui_insecure_cookie`). `auto` keeps the UI usable over plain HTTP on a trusted network. |
| `ui.links.trace` | none | A URL template that makes each request's trace ID a link into your trace viewer, such as Grafana's Explore on a Tempo data source: `{trace_id}` (required) is the ID, `{start_ms}` and `{end_ms}` the request's start and end (now, while it runs) in Unix milliseconds. JSON in the query, as Explore writes it, may be left as it is. Only requests whose spans were recorded get a link. Without a template the ID is shown to copy. |
| `ui.recent_requests` | `1000` | How many finished requests the live view keeps, newest first: minutes of a busy gateway's calls in some 0.5 MB, all of them in the first frame a page loads. Latency percentiles come from these too. |
| `ui.history.window` | `15m` | How far back the charts reach, for the gateway and each backend: long enough to see a trend; Grafana is where longer questions go. At least the resolution. |
| `ui.history.resolution` | `1s` | The history's slot: a chart that moves every second, 900 slots a series at the defaults. The stream sends the stats once a slot. |
| `ui.stream.interval` | `100ms` | The most often a stream sends changes to requests: they show within a tenth of a second, while a gateway relaying thousands of chunks a second costs ten frames a second. |
| `ui.stream.ping` | `15s` | A stream that sent nothing for this long sends a ping: well inside nginx's 60-second read timeout, and the page sees the stream is alive. |
| `ui.stream.max_streams` | `32` | The most streams open at once, one per open page; past it a page gets a 503. It bounds what a flood of streams costs in first frames and queues. |
| `ui.stream.buffer` | `64` | How many frames a stream may fall behind, some six seconds at the interval; past it aigw ends the stream and the page reconnects for a fresh first frame. aigw never waits for a slow page. |

The session cookie is `HttpOnly` and `SameSite=Strict`, on the UI's path. The UI's API answers no CORS, takes
writes only as JSON from its own pages, and never sends a Basic challenge a browser would cache.

## Backends

| Key | Default | Description |
|---|---|---|
| `backends[].name` | (required) | The model prefix: lowercase letters, digits, `_` or `-`. `ollama/gemma4:e2b` goes to the backend named `ollama`. |
| `backends[].apis` | (required) | The APIs the backend speaks, each with its base URL. The MVP knows `openai`. |
| `backends[].apis.<api>.base_url` | (required) | The API's base URL, e.g. `http://ollama.example.com:11434/v1`; aigw appends `/chat/completions` and so on. Credentials in it (`http://user:pw@…`) are refused: they'd show in spans and logs. Use `auth`. |
| `backends[].auth.bearer.token_file` | none | A file holding the token aigw sends as `Authorization: Bearer`. |
| `backends[].auth.bearer.token_env` | none | Or an environment variable holding it. |
| `backends[].auth.basic.username` | none | The Basic-auth username aigw sends. |
| `backends[].auth.basic.password_file` | none | A file holding its password. |
| `backends[].auth.basic.password_env` | none | Or an environment variable holding it. |
| `backends[].tls` | system roots | Client TLS for an `https` backend ([TLS](#tls)). On a backend with an `http` base URL it's an error: the settings would be ignored. `insecure_skip_verify` is a security relaxation. |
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
| `backends[].discovery.include` | all | Glob patterns (`*`, `?`, `[…]`) a model must match to be served, in every mode: a discovered list is filtered, a forwarded name checked ([restricting models](#restricting-models)). The key with no entries is an error. |
| `backends[].discovery.exclude` | none | Glob patterns that drop matching models, in every mode. |
| `backends[].discovery.models` | none | The static model list, with `enabled: false`. Ready at startup: such a backend never answers 503. A model on it that `include`/`exclude` leave out is an error. |
| `backends[].discovery.unknown_models` | `reject` | `forward` passes model names that aren't in the list through to the backend, which decides, if `include`/`exclude` let them through. Their metric label is `other`. |
| `backends[].headers.forward_to_backend` | none | Client request headers forwarded to this backend, besides the global list. |
| `backends[].headers.forward_to_client` | none | Backend response headers forwarded to the client, besides the global list. |
| `backends[].headers.set` | none | Fixed headers added to every request to this backend: `Name: { value_file: … }` or `{ value_env: … }`, never inline. |
| `backends[].capture_content` | inherit | Content capture for calls to this backend, unless the client's own setting says otherwise. |
| `backends[].inject_stream_usage` | `inject_stream_usage` | Ask the backend for usage in streams (`stream_options.include_usage`). Turn off for a backend that rejects it; its streams then have no token counts. |
| `backends[].max_response_body` | `max_response_body` | This backend's bound on a response that isn't streamed. |
| `backends[].pool.max_idle_conns` | `pool.max_idle_conns` | |
| `backends[].pool.max_conns` | `pool.max_conns` | |
| `backends[].pool.idle_conn_timeout` | `pool.idle_conn_timeout` | |
| `backends[].proxy_url` | `HTTPS_PROXY` / `NO_PROXY` | An HTTP, HTTPS or SOCKS5 proxy for this backend. It may carry the proxy's credentials (`http://user:pw@proxy…`); aigw shows the URL with the password hidden. |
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
| `max_response_body` | `128MiB` | The largest response that isn't streamed aigw reads from a backend, counted after decompression; a larger one fails the call with a 502 (`response_too_large`). Such a response is read whole before it's passed on, so without a bound one answer could exhaust memory. 128 MiB holds an embeddings batch of 2048 inputs at 3072 dimensions written as JSON numbers, twice over. Streams are relayed event by event and bounded per event instead. |

A call is retried only while nothing has reached the client, and never once the backend has answered with a 2xx: a
stream isn't retried once its first event is relayed, and a response cut short after its status isn't retried at all,
since the backend has usually done (and billed) the work by then. A retry after the backend received the request can make it generate twice, and can leave an orphaned stored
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
   alias `chat`, a request for `chat` takes the alias even if Ollama lists a model called `chat`. An alias whose
   target's backend the client may not use is invisible to that client: the name resolves as if the alias didn't
   exist, so nothing in the answer tells the client it does.
2. Otherwise the name is split on its first `/`, or goes to the default backend when it has none.
3. Then the same checks run for both: the client's backend restriction, the backend's readiness, whether it serves
   the model (lists it, or forwards ones it doesn't list that its filter lets through), and the client's model
   restriction. An alias whose target model the client may not use is invisible too.

An alias is listed in `/v1/models` exactly when a request naming it would route for that client, first and in config
order, with its target's entry under the alias's name. Responses name the alias under `rewrite_response_model`; every
signal aigw records names the real model instead, with the alias beside it ([metrics](metrics.md#aliases),
[tracing](tracing.md#aliases)).

Startup fails when a name repeats or would hide a backend's models, when a target's backend isn't configured, when a
static model list (`discovery.enabled: false`) lacks the target, or when the backend's discovery filter leaves the
target out, whether or not the backend forwards models it doesn't list. Whether a discovered backend lists the target
only discovery can tell: `aigw_alias_target_available`, a WARN line and an alert rule report a missing one
([operations](operations.md#aliases)).


## Costs

aigw puts a cost on every inference call it can price, and reports it in the response, on the GenAI span and events,
in the request log line and in the metrics ([metrics](metrics.md#costs), [tracing](tracing.md#costs)).

```yaml
costs:
  enabled: true                 # compute, record and report costs
  responses: true               # put costs in responses and prices in /v1/models
  currency: USD                 # every backend's currency, unless it sets its own

backends:
  - name: eu-cloud
    apis: { openai: { base_url: "https://llm.example.com/v1" } }
    costs:
      currency: EUR             # this backend's prices, and any cost it reports, are in euros
      prices:                   # per million tokens, in the backend's currency; the first match wins
        - { model: "Qwen/Qwen3-8B", input: 0.05, output: 0.20, cache_read: 0.01 }
        - { model: "*", input: 0, output: 0 }   # every other model: free, which is a known cost

clients:
  - name: partner-app
    costs: { responses: false } # this client never sees costs or prices
```

| Key | Default | Description |
|---|---|---|
| `costs.enabled` | `true` | Off: aigw computes, records and adds no cost anywhere. A backend's own cost fields still reach clients untouched, as any other part of its response does. |
| `costs.responses` | `true` | Put costs in clients' responses and prices in `/v1/models`. Off: aigw removes cost fields from what clients get, the backend's included, whether or not `costs.enabled` is on. Spans, events, logs and metrics record costs either way. |
| `costs.currency` | `USD` | The currency of every backend's prices and reported costs, unless the backend sets its own: an ISO 4217 code. US dollars by default, because that's what OpenRouter reports and what clients that show its costs assume. |
| `clients[].costs.responses` | `costs.responses` | The same as `costs.responses`, for one client. |
| `backends[].costs.currency` | `costs.currency` | The currency of this backend's prices, and of any cost it reports itself. |
| `backends[].costs.prices[].model` | (required) | An exact model ID or a glob, matched as `discovery.include` matches, against the model the backend knows. The first entry that matches wins. |
| `backends[].costs.prices[].input` | (required, or `output`) | Per million input tokens that weren't read from or written to a cache. |
| `backends[].costs.prices[].output` | (required, or `input`) | Per million output tokens that weren't reasoning. |
| `backends[].costs.prices[].cache_read` | `input` | Per million input tokens read from a cache. |
| `backends[].costs.prices[].cache_write` | `input` | Per million input tokens written to a cache. |
| `backends[].costs.prices[].reasoning` | `output` | Per million reasoning tokens. |
| `backends[].costs.prices[].request` | `0` | Per call, on top of the token prices. |

Prices are in the backend's currency per million tokens, as providers' price pages state them. A cost of 0 is a known
cost, unlike an unknown one.

Where a call's cost comes from, once its usage is known:

| Situation | Cost | Source |
|---|---|---|
| A configured price applies to the backend's model, and the backend reported usage | computed from the usage and the price | `local` |
| … and the backend also reported a cost | the computed one; the backend's is replaced | `local` (`local_over_provider`) |
| No configured price applies, and the backend reported a cost (as OpenRouter does) | the backend's | `provider` |
| A configured price applies, but the backend reported no usage | unknown (`no_usage`) | |
| The call failed or was cancelled before the backend reported usage or a cost | unknown (`call_failed`) | |
| No configured price, and no reported cost | unknown (`no_price`) | |
| The backend's cost isn't a finite number of at least 0 | unknown (`bad_provider_cost`), unless a price applies | |

- The price follows the real model: for an alias, its target's. An alias has no price of its own.
- Only the attempt that answered is priced; a stream cut off before its usage has an unknown cost.
- A BYOK call through OpenRouter (on the user's own provider key) costs OpenRouter's fee plus the provider's charge.
- A cost the backend reports is taken to be in the backend's currency. aigw never converts between currencies.

How a cost is computed, with usage as the GenAI conventions count it (input includes cached tokens, output
includes reasoning tokens), each token priced once:

```
( (input − cache_read − cache_write) × input + cache_read × cache_read + cache_write × cache_write
  + (output − reasoning) × output + reasoning × reasoning ) / 1 000 000  +  request
```

What clients see, in OpenRouter's shape, so a client that shows OpenRouter's costs shows aigw's the same way:

- **`usage.cost`** in a chat completion, an embeddings response or a stream's usage chunk, and in a Responses API
  response's `usage`, including in its `response.completed` event. It's written as a plain decimal (`0.0000043`).
- **`usage.cost_currency`** beside it, an ISO 4217 code that OpenRouter doesn't have. Clients made for OpenRouter
  ignore it and show `cost` with `$` whatever the currency; a client that reads it can show euros as euros.
- **A computed cost replaces the backend's fields:** `cost` becomes aigw's figure, `is_byok` becomes `false`, and
  `cost_details` goes, so a client that reads `cost_details` for BYOK shows aigw's figure. A cost the backend
  reported passes through as it sent it, with only `cost_currency` added.
- **An unknown cost** leaves the usage object without `cost`, rather than claiming the call was free.
- **Streams** carry usage only for clients that ask, by `stream_options.include_usage` or OpenRouter's
  `usage: { include: true }`, or with `streaming.forward_usage: always`. The cost is recorded either way.
- **`/v1/models`** entries with a configured price get OpenRouter's `pricing` object: per-token prices as decimal
  strings (`prompt`, `completion`, `input_cache_read`, `input_cache_write`, `internal_reasoning`, and `request`
  when there's a fee), plus `currency`. An alias's entry has its target's. Otherwise the backend's own entry passes
  through, an OpenRouter backend's `pricing` included.

Startup fails when a currency isn't three capital letters, when a price is negative or not a number, when an entry
sets neither `input` nor `output` or has an invalid glob, and when an entry can never match (a duplicate, or anything
after `"*"`). `aigw check-config` shows each backend's currency and prices with their defaults filled in, each
client's `costs.responses`, and the price each alias's target gets.

## Store

Where aigw keeps state across restarts, when it's given somewhere ([store](store.md)). Without `store.driver` there's
no store and aigw is stateless, as it always was. With one, aigw runs only while its store works: it doesn't start
without it, and while the store is down it refuses everything but the web UI and fails both probes. What it keeps is
switched on below, one feature at a time; what clients spent is kept unless it's switched off.

| Key | Default | Description |
|---|---|---|
| `store.driver` | none | The kind of store: `sqlite`, or none. |
| `store.timeout` | `10s` | Bounds each store operation, opening it included: far above what a healthy local disk needs, short enough that a hung store shows. |
| `store.ping_interval` | `5s` | How often aigw checks the store with a tiny write. aigw refuses requests while the store is down, so a failure must show quickly: within one interval and one ping timeout. |
| `store.ping_timeout` | `5s` | How long a check may take before it counts as failed. A heartbeat write takes milliseconds on a healthy disk; one unanswered after 5 s means the store isn't keeping up. |
| `store.sqlite.path` | (required with `sqlite`) | The database file, on a volume that outlives the container, e.g. `/var/lib/aigw/aigw.db`. Its directory must exist and be writable by aigw (SQLite keeps a `-wal` file beside it); aigw creates the file with mode 0600. One aigw at a time: a second on the same file stops at once. Not on a network filesystem. |
| `store.sqlite.busy_timeout` | `5s` | How long a write waits for SQLite's own lock, as during a checkpoint, before it fails. |
| `store.live.enabled` | `false` | Keep the web UI's live view across restarts: the recent requests, the totals and the history ([store](store.md#the-live-view)). Needs `ui.enabled` and a driver. |
| `store.live.instance` | `default` | The name this aigw's view, sessions and clients' spending are kept under (a client's limit counts every instance's): letters, digits, `.`, `_` or `-`. It matters only when several instances use the same store in turn (with SQLite, one aigw at a time). |
| `store.live.flush_interval` | `5s` | How often what changed is saved: the most a crash can lose. Even at thousands of requests a second, a save every 5 s is one small transaction. |
| `store.live.max_age` | `168h` | The longest a finished request is kept, whatever the instance: a quiet gateway's last requests over a long weekend, and a bound on how long client addresses stay on disk. |
| `store.live.client_details` | `true` | Keep client addresses and user agents in the saved requests, as the UI shows them. `false` saves requests without them, and clears them from what earlier runs saved. |
| `store.clients.enabled` | `false` | Let admins make clients in the web UI, kept in the store and in force at once ([store](store.md#clients)). Needs a driver. The config file's clients stay as they are, read-only in the UI. Turning it off takes the clients made in the UI out of force (their credentials are refused) without deleting them. |
| `store.clients.max_clients` | `1000` | The most clients the store holds: far above what one team manages by hand, and a bound on the series in `/metrics`. |
| `store.clients.max_tokens` | `10` | The most tokens one client made in the UI may have: room for rotation and a few parallel deployments. |
| `store.clients.max_description` | `500` | The longest description, token label and model pattern of a client made in the UI, in characters. |
| `store.clients.max_model_patterns` | `100` | The most model patterns, include and exclude together, a client made in the UI may have: far above a hand-kept list, and a bound on the matching each of the client's requests and model lists does. |
| `store.clients.audit_max_age` | `8760h` | How long the audit of changes to clients is kept: a year of who changed what, the period audits usually ask about. Pruned at startup and with each change. |
| `store.sessions.enabled` | `false` | Keep the web UI's logins across a clean restart ([store](store.md#sessions)). With it on, a restart no longer logs everyone out, so it stops being a way to end every session. Needs `ui.enabled` with users and a driver. Turning it off deletes the kept sessions at the next start. |
| `store.spending.enabled` | on with a store | Keep what clients spent across restarts, so their [spending limits](#spending-limits) hold over one ([store](store.md#spending)). Off, a restart starts every limit from zero, as without a store, and what was kept is deleted at the next start. |
| `store.spending.flush_interval` | `1s` | How often new spending is saved: the most a crash can lose, and so spend again. A save writes a few rows, and only when something was spent. |

## Telemetry

Traces and logs are exported over OTLP. [Tracing](tracing.md) describes the spans, events and environment variables.

| Key | Default | Description |
|---|---|---|
| `telemetry.resource` | none | Extra resource attributes, e.g. `deployment.environment.name: prod`. `service.name` defaults to `aigw`. |
| `telemetry.otlp.endpoint` | none | The OTLP endpoint traces and logs share: a base URL, to which HTTP adds `/v1/traces` or `/v1/logs`. Credentials in it are refused, from the file or an `OTEL_*` variable: send them as headers. |
| `telemetry.otlp.protocol` | `http/protobuf` | `http/protobuf` or `grpc`. |
| `telemetry.otlp.headers_file` | none | A file of `key=value` headers sent with every export (lines or commas), e.g. a token. |
| `telemetry.otlp.headers_env` | none | Or an environment variable holding them, in the `OTEL_EXPORTER_OTLP_HEADERS` form. |
| `telemetry.otlp.tls` | system roots | Client TLS ([TLS](#tls)), for an `https` endpoint only. `insecure_skip_verify` here is a security relaxation (`otlp_insecure_skip_verify`). |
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
| `telemetry.traces.ui` | `false` | Trace the web UI's API requests (its files never are). |
| `telemetry.traces.store` | `false` | Trace the store's work that no traced request caused: opening it, its health checks, the live view's saves and restore, sessions kept and restored, clients loaded, what they spent loaded and saved, the audit's pruning, and admins' changes whose UI request isn't traced. Off by default, as the saves and checks come every few seconds. Store work a traced request causes is traced with it. |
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
| `logging.levels` | none | Levels per component: `main`, `config`, `server`, `auth`, `gateway`, `backend`, `discovery`, `telemetry`, `ui`, `store`. |
| `logging.request_line` | `true` | One INFO line per request. |
