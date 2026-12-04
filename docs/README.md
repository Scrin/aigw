# aigw documentation

- [Configuration reference](configuration.md): every setting, its default and its scope, the smallest config, secrets.
- [Metrics reference](metrics.md): every metric at `/metrics`, its labels and their values, and what a change means.
- [Tracing, events and content capture](tracing.md): the spans, propagation, sampling, GenAI events, content capture,
  and the `OTEL_*` variables.
- [Operations](operations.md): the image, TLS and the network, probes, shutdown, secrets, security relaxations, logs.
- [How aigw is built](architecture.md): the API-neutral core, API modules and translators, a request's way through,
  and how to add an API.

The repository's [`deploy/`](../deploy) has the full example config, a Grafana dashboard and Prometheus alert rules.
