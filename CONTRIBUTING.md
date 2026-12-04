# Contributing

Issues and pull requests are welcome. Before sending a change:

```sh
go build ./...
go test -race -shuffle=on ./...
golangci-lint run
golangci-lint fmt
go tool govulncheck ./...
go tool -modfile=tools/go.mod actionlint   # after changing .github/workflows
go run ./internal/tools/notices     # after changing dependencies
```

CI runs the same commands. [`CLAUDE.md`](CLAUDE.md) lists the conventions the code follows; the most important:

- Generic product: `example.com` hosts, no names from any real deployment.
- Everything that happens gets a metric, documented in `docs/metrics.md`; every setting is documented in
  `docs/configuration.md`. Tests fail when either falls behind.
- The core never imports an API module or Prometheus.
- Comments and user-facing text use British spelling.

By contributing you agree that your contribution is licensed under the GNU General Public License, version 3 or later.
