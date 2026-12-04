# Running aigw

## The image

The image is `ghcr.io/scrin/aigw`: a static binary on distroless (`static-debian13:nonroot`), running as UID 65532,
with no shell. It reads `/etc/aigw/aigw.yaml` unless `--config` or `AIGW_CONFIG` says otherwise, and listens on
`:8080`. Tags: `edge` from the main branch, `sha-<commit>`, and `v<version>` and `<major>.<minor>` for releases.

```sh
docker run -d --name aigw -p 8080:8080 \
  -v /srv/aigw/aigw.yaml:/etc/aigw/aigw.yaml:ro \
  -v /srv/aigw/secrets:/run/secrets:ro \
  ghcr.io/scrin/aigw:edge
```

Check a config before deploying it: `docker run --rm -v …:/etc/aigw/aigw.yaml:ro ghcr.io/scrin/aigw:edge check-config`.
The licence and third-party notices are in `/usr/share/doc/aigw/`; `aigw version --notices` prints the notices.

## TLS and the network

aigw listens on plain HTTP. Bearer tokens and Basic-auth passwords travel in every request, so put a reverse proxy
that terminates TLS in front of it (Traefik, Caddy, nginx, an ingress), and bind aigw to the network only that proxy
reaches. List the proxy in `server.trusted_proxies`, so logs and spans record clients' addresses from
`X-Forwarded-For`; a header from anyone else is ignored. Connections from aigw to backends and OTLP endpoints can use
TLS (`tls` blocks).

## Probes

- `/healthz` answers 200 while the process serves.
- `/readyz` answers 200 when ready by `server.readiness` (by default, once one backend's models are known) and 503
  otherwise, and during shutdown. `aigw_ready` shows the same.

Both are unauthenticated and reveal nothing else.

## Shutdown

On SIGTERM or SIGINT aigw stops accepting connections, turns `/readyz` to 503, and lets requests finish for
`server.shutdown_grace` (30 s). Requests still running then are cancelled (their backends stop generating), counted
in `aigw_shutdown_cut_requests_total`, and recorded with the outcome `shutdown`. Queued spans and log records are
sent before the process exits. A separate `/metrics` listener stays up until the API has drained.

## Secrets

- Client and `/metrics` credentials exist only as hashes: `aigw token` makes a token and its hash, `aigw hash` hashes a
  password read from stdin (never from an argument, so it can't land in shell history).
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
| `content_capture` | Prompts and responses go to the telemetry backends. |
| `trace_logging` | `logging.level: trace` (or a component at trace) writes request and response bodies to the log. |

## Content capture and personal data

With content capture on, aigw records whatever users send and receive, which often includes personal data, in the
telemetry backends (Tempo, Loki), capped per attribute. Users aren't asked, and their client software can't opt out:
the decision is the operator's. Tell your users, and give the telemetry backends the retention and access control
that data needs.

## Logs

One JSON line per event on stdout (`logging.format: text` for people), with `level`, `component`, a short stable
`msg`, and `trace_id`/`span_id` when the line belongs to a recorded trace. Levels: TRACE (every step, and bodies),
DEBUG (each unit of work), INFO (one line per request), NOTICE (starts, stops, config loaded, backends coming up or
going down), WARN (failures aigw carries on from), ERROR, CRITICAL.
