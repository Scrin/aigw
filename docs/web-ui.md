# The web UI

aigw can serve a web UI that shows what it's doing as it happens. For viewers it's read-only; admins can also manage
clients made in the UI and reset the totals, history and finished requests ([store](store.md#clients)). Without a
store it keeps nothing between restarts, so every total is since aigw started; a store can keep the view and the
logins across restarts ([store](store.md#the-live-view)). It's off by default; `ui.enabled: true` and `ui.auth` turn
it on ([configuration](configuration.md#web-ui)).

```yaml
ui:
  enabled: true
  auth:
    users:
      - name: alice
        basic: { username: alice, password_hash: "$argon2id$…" }   # from `aigw hash`
```

![The overview: requests in flight and per second, errors, refusals, output tokens and chunks per second, p95 latency and time to first chunk; totals since startup; charts of requests, tokens and requests in flight; the requests in flight and the latest finished](images/web-ui-overview.png)

## Serving it

The UI is part of the binary in the image. A binary built from source without `-tags embed` has no UI, and refuses
to start with `ui.enabled: true`: build the UI first (`npm run build` in `web/`), then `go build -tags embed`.

- **Where:** at `/ui/` under `server.base_path` on the API listener, by default. `ui.path` moves it; `ui.listen` puts
  it on a listener of its own instead, which keeps it off an API port that's reachable from the internet.
- **The root:** a browser that opens the API listener's root (`/`, or `server.base_path` + `/`) is sent to the UI.
  aigw tells a browser loading a page by `Sec-Fetch-Mode: navigate`, which every current browser sends then, or by an
  `Accept` header that names `text/html`; anything else there (an API client, curl, a probe) gets the 404 it always
  got. `ui.root_redirect: false` turns this off. With `ui.listen`, the API listener's root is the 404 for everyone,
  and the UI's own listener sends its root to the UI.
- **Behind a reverse proxy:** pass the UI's path to aigw like the API. For the session cookie to be `Secure`, the
  proxy must be in `server.trusted_proxies` and set `X-Forwarded-Proto` (below).

## The pages

- **Overview:** what's happening now: requests in flight and streaming, requests, errors and refusals per second,
  output tokens per second (as usage arrives) beside chunks per second (live), p95 duration and time to first chunk;
  the totals since they began (aigw's start, or with `store.live` the kept view's start or an admin's reset); charts
  of requests, tokens and requests in flight over the history window; the requests in flight and the latest
  finished; the backends' state. Banners, on every page, say when the page lost the stream, when aigw restarted and
  whether its totals were kept, when its store is down, and when it isn't ready or is shutting down.
- **Requests:** those in flight and the last finished, with the client's address, filterable by client, backend and
  outcome, and searchable by ID, trace ID (paste a client's `X-Trace-Id`), model, client or address. A request opens
  beside the list with everything aigw knows of it: its user agent, what its model resolved to, its attempts and
  retries, time to first chunk, usage, cost, and its trace ID, a link with `ui.links.trace`.
![A request opened beside the list: when it arrived and ended, its client, address and user agent, the alias it named and the model it was routed to, its status and outcome, duration, time to first chunk, chunks, attempts, tokens, cost and trace](images/web-ui-request.png)

- **Backends:** each backend's state and last discovery poll, requests in flight, rates, failures, p50 and p95
  latency, retries, tokens and cost; a backend opens to its chart, its attempts by outcome and retries by what
  failed, its models with their figures, its model filter (`discovery.include` and `exclude`, which bound what it
  forwards too), and the aliases that point at it.
- **Clients:** each client's source (config file or web UI), state (disabled, or held back, and for admins why),
  backends, models (its include and exclude patterns; one for a backend the client may not use is shown struck through,
  as inactive), [spending limits](configuration.md#spending-limits), capture mode, requests in flight, rates, refusals
  by reason, tokens, cost and when it was last seen. Each spending limit has a bar with the percentage used, rounded
  down, so 100% is a limit that's used up, and the time to its reset; the bar changes colour from 80%, the amounts show
  on hover, and calls of unknown cost, which count as nothing, are listed below it. Without a store, it says since when
  it's counted, if aigw started after the day, week or month did. For admins, with `store.clients`: a new client (its
  settings, and a token, a Basic username and password, or both, each typed, generated or given as its hash), and for
  each client made in the UI its settings, tokens, password, an export as YAML for the config file, and deletion
  (confirmed by typing its name); and the audit of every change. A credential's field is marked so the browser doesn't
  fill in the admin's own password; a credential is shown only until it's saved. The settings' model patterns
  ([restricting models](configuration.md#restricting-models)) come with a preview of what the draft leaves the client,
  from the backends' lists as they stand: how many models it sees and which, and a warning on a pattern that matches
  none, as a misspelt model's name does. It refreshes when the form opens, when a pattern field is left, and when the
  backends change. The form's spending limits have a field for each currency the backends bill in, by day, week and
  month, and say which backends' calls a limit without their currency would refuse. The audit shows a limit's old and
  new amounts.
- **Models:** each model's requests, failures, mean duration and time to first chunk, output tokens per second,
  tokens and cost; each alias's target and whether it routes now.
- **Status:** the version, uptime, readiness and its rule, the security relaxations, credential checks by realm and
  result, the auth cache and password-check queue, the OTLP export, HTTP requests in flight by route, Go's runtime,
  and the store, when there is one: its driver, schema version, state, last check, size and operations
  ([store](store.md)). While the store is down, aigw refuses everything but the web UI, and every page says so in a
  banner with the store's error. For admins, a reset of the totals, history and finished requests, here and in the
  store, confirmed in a second step.
- **Settings:** every effective setting and where its value came from, as `aigw check-config` prints it: hashes
  masked, secrets only ever named, under a banner naming the security relaxations in force. Every UI user sees them.

Text that comes from requests (model names, user agents, client names) is shown as text, never as markup or links.

## The live view

The UI shows what aigw is doing as it happens, kept in aigw's memory, since aigw started, or with `store.live`
since the store began keeping it ([store](store.md#the-live-view)):

- **Requests:** those in flight, with their phase (routing, waiting for the backend, waiting to retry, streaming),
  attempts and retries, and chunks so far; and the last `ui.recent_requests` (1000) that finished, with outcome,
  status, time to first chunk, duration, tokens, cost and trace ID. Listed are the inference requests that passed
  authentication, those refused before reaching a backend included. Failed logins and model-list requests are
  counted, not listed, so neither a flood of wrong credentials nor an agent polling `/v1/models` pushes real calls
  out of the list. No prompts or outputs, whatever the capture mode.
- **Totals** since startup (or since the kept view began, or an admin's reset), for the gateway and by backend,
  client, model and alias: requests by outcome, refusals by reason, tokens by class, cost by currency, chunks, mean
  duration and time to first chunk; a backend's attempts and retries.
- **Rates** over 10 s, 1 min and 5 min, and for the gateway and each backend **charts** over `ui.history.window`
  (15 min) in slots of `ui.history.resolution` (1 s): requests and errors, tokens in and out, chunks, cost, requests
  and streams in flight. Output tokens come with a call's usage, which most backends send at its end, so their rate
  comes in bursts; chunks per second is the live measure beside it.
- **Latency:** p50, p95 and p99 of duration and time to first chunk over the last minute and five minutes, for the
  gateway and each backend, from the finished requests kept.
- **Backends and aliases:** readiness, the last discovery poll, the model list and the filter on it; whether each
  alias routes now.
- **Internals:** credential checks by realm and result, the auth cache and password-check queue, the OTLP export
  queues, drops and failures, HTTP requests in flight by route, Go's goroutines, heap and GC.

### Trace links

With `ui.links.trace`, a request's trace ID links into your trace viewer, opened in a new tab. For Grafana's Explore
on a Tempo data source:

```yaml
ui:
  links:
    trace: 'https://grafana.example.com/explore?left={"datasource":"tempo","queries":[{"query":"{trace_id}","queryType":"traceql"}],"range":{"from":"{start_ms}","to":"{end_ms}"}}'
```

`{trace_id}` is the trace's ID, `{start_ms}` and `{end_ms}` the request's start and end (now, while it runs) in Unix
milliseconds. A request has a trace ID only when its spans were recorded: one the sampler dropped, or one served with
tracing off, shows none rather than a link to nothing.

Models are counted as the metrics label them: names a backend forwards without listing them share `other`, so the
counts stay bounded; a request's own record keeps the name as sent.

### The stream

A page gets all of it from one stream of server-sent events, `GET {ui}/api/stream`: first a `snapshot` of everything,
then `requests` (requests that started, moved on, streamed more or ended) at most every `ui.stream.interval`
(100 ms), `stats` once a slot (the slot that ended, and the totals and rates that changed), `backends`, `aliases`,
`server` (readiness, shutdown, the store) and `clients` (an admin's change) when they change, and a `ping` after
`ui.stream.ping` (15 s) without any other.
Before aigw ends a stream it says why in a `bye`. A page that falls `ui.stream.buffer` frames behind is cut off and
reconnects for a fresh snapshot: aigw never waits for a page. The changes are encoded once, whatever the number of
streams, and at most `ui.stream.max_streams` (32) are open at once.

A script can follow the stream with a UI user's token:

```sh
curl -N -H "Authorization: Bearer aigw_…" https://aigw.example.com/ui/api/stream
```

Behind a reverse proxy, the stream needs the proxy not to buffer it: aigw sends `X-Accel-Buffering: no`, which turns
nginx's buffering off, and a ping well inside nginx's 60-second read timeout. Other proxies need buffering off for
`{ui}/api/stream`. Browsers open at most six connections to one host over HTTP/1.1, and each open page holds one;
HTTP/2 between the browser and the proxy lifts that.

## Logging in

UI users are configured in `ui.auth.users`, separate from the API's clients: an API client's token doesn't open the
UI, and a UI password doesn't open the API. Each user has a password, for the login page, and may have tokens, for
scripts.

- **The login page** takes a username and password. A wrong username and a wrong password get the same answer, and
  take as long, so the page doesn't say which users exist.
- **A session** follows a login, held in aigw's memory, in a cookie that's `HttpOnly` and `SameSite=Strict`. It ends
  at logout, after `ui.auth.session.idle_timeout` (8 h) unused, after `max_lifetime` (a week) in any case, or when
  `max_sessions` (1000) are open and a newer login needs the room. A restart logs everyone out, unless
  `store.sessions` keeps the sessions across a clean restart ([store](store.md#sessions)).
- **The cookie is `Secure`** when the browser reached aigw over HTTPS: a reverse proxy in `server.trusted_proxies`
  says so with `X-Forwarded-Proto: https`. Over plain HTTP, on a trusted network or `localhost`, it isn't, so the UI
  still works there. `ui.auth.session.secure_cookie` can make it `always` or `never` (a security relaxation).
- **Scripts** can use the UI's API with a UI user's token (`Authorization: Bearer <token>`) or password (Basic),
  checked on each request, without a session.
- **Roles:** a `viewer`, the default, sees everything and changes nothing. An `admin` may also make, change and
  delete clients (with `store.clients`), read their audit, and reset the live view's totals, history and finished
  requests. Roles map
  to permissions in one table, so a later role is one row. `ui.auth: none` never grants admin: every change is then
  refused with 403. Admins' scripts can use the same API with the user's token.

aigw doesn't slow down or lock out failed logins. Choosing strong passwords is the operator's part (a token from
`aigw token` makes a good one), and so is putting rate limits or a firewall in front of a UI served beyond a trusted
network. Failed logins are counted in `aigw_auth_attempts_total{realm="ui"}`, and each is an INFO line, `ui login
refused`, with its client address (not the username, which people sometimes type their password into). Logins and
logouts are NOTICE lines.

### Without auth

`ui.auth: none` leaves the UI open to anyone who reaches it, for a trusted network or a UI behind an authenticating
reverse proxy. It's a security relaxation: aigw warns about it at startup and shows it in
`aigw_config_relaxed_security`. Anyone who reaches an open UI sees every request's client, model, address and cost,
and the settings.

A web page someone on that network opens could point a name of its own at aigw's address after it loads (DNS
rebinding) and read the UI through their browser. So an open UI answers only requests addressed to its own names:
IP addresses, `localhost`, names without a dot, the listeners' hosts, and `ui.allowed_hosts`. Any other name gets a
403, counted as `aigw_ui_refused_total{reason="unknown_host"}`. If people reach aigw by a name it doesn't know, add it
to `ui.allowed_hosts`.

## Managing clients from a script

What the Clients page does, a script can do with an admin's token (`Authorization: Bearer <token>`), under
`{ui}/api/`. Every change, a DELETE or a reset included, is sent with `Content-Type: application/json` and a JSON
body (`{}` when there's nothing to say); requests from other sites' pages are refused, and a script's, which carry no
`Origin`, are not. Answers are JSON; a refusal is
`{"error": "…", "kind": "…"}`, with the error saying what to change.

| Request | Does |
|---|---|
| `GET clients` | Every client, with its source, state and settings, and for a client made in the UI its revision and who made and changed it; for admins also its tokens' IDs and labels, its Basic username, and why it's held back. Never a credential or a hash. Viewers may read it too, without the admins' part. With `costs.enabled`, also `currencies` (each currency the backends bill in, with those backends) and `time_zone` (`limits.time_zone`), for a spending limit's form. |
| `POST clients` | Makes a client: `name`, and any of `description`, `enabled`, `backends` (a list, or `null` for every backend), `models` (`{"include": [...], "exclude": [...]}` with `<backend>/<model>` patterns, either list left out for none, or `null` for every model), `max_request_body` (bytes), `forward_usage`, `sees_costs`, `limits` (`{"spending": {"daily": {"EUR": 1}}}`, with any of `daily`, `weekly` and `monthly`, or `null` for no limit), with `token` (`{"label", "token"}` or `{"label", "hash"}`) and/or `basic` (`{"username", "password"}` or `{"username", "password_hash"}`). 201 with the client. |
| `PATCH clients/{name}` | Changes its settings: `revision` (as read) and the fields to change. `null` sets `max_request_body` and `sees_costs` back to the config's, `backends` to every backend, `models` to every model and `limits` to no limit; `""` sets `forward_usage` back to the config's. `models` changes include and exclude together, and `limits` every window: one left out is removed. 409 if it changed since. |
| `POST clients/preview-models` | What a draft restriction would leave a client, changing nothing: `{"backends", "models"}` as above. `visible` is what its `/v1/models` would list (`{"id"}`, with `"alias": true` for an alias); `backends` each backend's `may_use`, `ready`, `forwards`, `listed` and `allowed` counts; `patterns` each pattern's `list`, `matches` among the listed models of the backends it names (`null` while one hasn't been discovered), `inactive`, and `forwards` when a backend it names forwards names it doesn't list, which it may match too. A draft a save would refuse gets the same 400. It doesn't need the store. |
| `DELETE clients/{name}?revision=N` | Deletes it, its tokens and password. |
| `POST clients/{name}/tokens` | Adds a token: `{"label", "token"}` or `{"label", "hash"}`. |
| `DELETE clients/{name}/tokens/{id}` | Revokes one. |
| `PUT clients/{name}/basic` | Sets or replaces the Basic username and password: `{"username", "password"}` or `{"username", "password_hash"}`. |
| `DELETE clients/{name}/basic` | Removes them. |
| `GET clients/{name}/export` | `{"yaml": "…"}`: the client for the config file's `clients` list, with its hashes. Only clients made in the UI. |
| `POST credentials/generate` | `{"kind": "token"}` or `{"kind": "password"}`: a fresh one, kept nowhere. |
| `GET audit?before=ID&limit=N` | The audit, newest first, 100 at a time (at most 1000). |
| `POST live/reset` | Forgets the totals, history and finished requests, here and in the store. |

Each change answers with the client as it is now; a deletion and a reset answer 204. Changes, exports and the audit
need the store up; while it's down
they get 503 with `Retry-After`, and nothing changes. A user who isn't an admin gets 403.

```sh
curl -H "Authorization: Bearer aigw_…" -H "Content-Type: application/json" \
  -d '{"name":"ci","backends":["ollama"],"token":{"label":"pipeline","token":"aigw_…"}}' \
  https://aigw.example.com/ui/api/clients
```

## Other sites

The UI's pages and API are for its own origin only:

- **No CORS.** `server.cors` applies to the API, never to the UI: another site's page can't read it.
- **Writes only as JSON from its own pages.** Every write (logging in and out, and an admin's changes, DELETEs
  included) must send JSON, which a page on another origin can't
  send without a preflight the UI never answers, and must come from the UI's own origin, as browsers say in
  `Sec-Fetch-Site` or `Origin`. Anything else gets a 403 or 415, counted as `cross_site` or `not_json`.
- **No Basic challenge.** A 401 from the UI asks for a Bearer token: a Basic challenge would make a browser prompt,
  then attach the password it cached to every request by itself, which is what lets another site act with it.
- **A strict Content Security Policy** on every response: the UI loads only its own files and talks only to its own
  API; no other site may frame it.
