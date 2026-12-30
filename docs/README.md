# dumbwaiter documentation

English · [Русский](README.ru.md)

The [quick start](../README.md#quick-start) shows how to serve your first file from a bucket. If you don't have a bucket, start the [local stack with test files](monitoring.md#start-the-stack).

Run commands that use `make`, `deploy/` or `scripts/` from the repository root unless noted otherwise. To install from a release archive, see [systemd](host.md#systemd).

## Configuration

- [Configuration and request handling](configuration.md) — S3 connections, routing, headers, limits, timeouts and shutdown.
- [YAML reference](../config.example.yaml) — all settings with comments.
- [Upgrading](../CHANGELOG.md) — changes by version and incompatible settings.

## Deployment

- **Kubernetes:** [where to terminate TLS](kubernetes.md#where-to-terminate-tls), [Helm](kubernetes.md#helm), [Kustomize](kubernetes.md#kustomize), [HTTP/3 limitations](kubernetes.md#tls-and-http3-limitations).
- **Standalone server:** [Docker Compose with or without Caddy](host.md#docker-compose), [systemd](host.md#systemd), [issuing and renewing certificates](host.md#certificates-outside-kubernetes).
- **Admin port access:** [Helm selectors](kubernetes.md#metrics-access), [access matrix, CNI checks and reports](cni.md).

## Operations

- [Prometheus metrics](metrics.md) — label values, scraping in Kubernetes and PromQL examples.
- [Local monitoring](monitoring.md) — VictoriaMetrics, VictoriaLogs, Grafana, alerts and troubleshooting.
- [Load testing with k6](load-testing.md) — short profiles, a 72-hour run and how to compare results.
- [Metrics audit](reports/metrics-audit.md) — what the metrics tell you about availability and latency.

## Development

- [Builds and tests](development.md) — Make targets, RustFS integration, fuzzing and code coverage.
- [Releases](development.md#releases) — versioning, publishing and artifact signatures.
- [Security](../SECURITY.md) — required checks and how to report a vulnerability privately.
