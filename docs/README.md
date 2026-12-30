# aigw documentation

- [Configuration reference](configuration.md): every setting, its default and its scope, the smallest config, secrets,
  restricting models, spending limits, aliases and costs.
- [Metrics reference](metrics.md): every metric at `/metrics`, its labels and their values, what a change means,
  aliases, costs and spending limits.
- [Tracing, events and content capture](tracing.md): the spans, aliases and costs on them, propagation, sampling,
  GenAI events, content capture, and the `OTEL_*` variables.
- [Operations](operations.md): the image and its tags, backends, the dashboard and alerts, aliases, costs, spending
  limits, TLS and the network, CORS, probes, the store, shutdown, secrets, security relaxations, content capture, logs.
- [The web UI](web-ui.md): the live view, serving it, logging in, roles, managing clients (and previewing a model
  restriction) from a script, and how it keeps other sites out.
- [The store](store.md): keeping state across restarts, what configuring one means, the live view and logins kept,
  what clients spent, clients made in the web UI and their audit, SQLite, upgrades, rollbacks and backups.
- [How aigw is built](architecture.md): the API-neutral core, API modules and translators, a request's way through,
  and how to add an API.

The repository's [`deploy/`](../deploy) has the full example config, a Grafana dashboard and Prometheus alert rules.
