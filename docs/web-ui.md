# The web UI

aigw can serve a web UI that shows what it's doing as it happens. It's read-only: it changes nothing in aigw. It keeps
nothing between restarts, so every total is since aigw started. It's off by default; `ui.enabled: true` and
`ui.auth` turn it on ([configuration](configuration.md#web-ui)).

```yaml
ui:
  enabled: true
  auth:
    users:
      - name: alice
        basic: { username: alice, password_hash: "$argon2id$…" }   # from `aigw hash`
```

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

## Logging in

UI users are configured in `ui.auth.users`, separate from the API's clients: an API client's token doesn't open the
UI, and a UI password doesn't open the API. Each user has a password, for the login page, and may have tokens, for
scripts.

- **The login page** takes a username and password. A wrong username and a wrong password get the same answer, and
  take as long, so the page doesn't say which users exist.
- **A session** follows a login, held in aigw's memory, in a cookie that's `HttpOnly` and `SameSite=Strict`. It ends
  at logout, after `ui.auth.session.idle_timeout` (8 h) unused, after `max_lifetime` (a week) in any case, or when
  `max_sessions` (1000) are open and a newer login needs the room. A restart logs everyone out.
- **The cookie is `Secure`** when the browser reached aigw over HTTPS: a reverse proxy in `server.trusted_proxies`
  says so with `X-Forwarded-Proto: https`. Over plain HTTP, on a trusted network or `localhost`, it isn't, so the UI
  still works there. `ui.auth.session.secure_cookie` can make it `always` or `never` (a security relaxation).
- **Scripts** can use the UI's API with a UI user's token (`Authorization: Bearer <token>`) or password (Basic),
  checked on each request, without a session.
- **Roles:** every user is a `viewer` for now, who sees everything and changes nothing.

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

## Other sites

The UI's pages and API are for its own origin only:

- **No CORS.** `server.cors` applies to the API, never to the UI: another site's page can't read it.
- **Writes only as JSON from its own pages.** Logging in and out must send JSON, which a page on another origin can't
  send without a preflight the UI never answers, and must come from the UI's own origin, as browsers say in
  `Sec-Fetch-Site` or `Origin`. Anything else gets a 403 or 415, counted as `cross_site` or `not_json`.
- **No Basic challenge.** A 401 from the UI asks for a Bearer token: a Basic challenge would make a browser prompt,
  then attach the password it cached to every request by itself, which is what lets another site act with it.
- **A strict Content Security Policy** on every response: the UI loads only its own files and talks only to its own
  API; no other site may frame it.
