# dumbwaiter

English · [Русский](README.ru.md)

**dumbwaiter** serves static sites from S3-compatible storage. The proxy uses the `Host` header to select a site, bucket and prefix. A single process can serve multiple domains, even across different storage providers.

- Supports `GET` and `HEAD`, byte ranges, conditional requests and compressed objects.
- Serves `index.html` for directories and supports single-page apps and custom `404` pages.
- Reads public buckets anonymously and signs requests to private buckets with SigV4.
- Runs behind an Ingress, Gateway or Caddy, or handles TLS, HTTP/2 and HTTP/3 directly.

## Quick start

Download and unpack a [release](https://github.com/jtprogru/dumbwaiter/releases) or build from source with `make build && cd dist` (Go 1.26+, GNU Make).

Create `config.yaml` next to the binary. This example serves `localhost` from a public bucket. Set your endpoint, region and bucket name, and put `index.html` at the root of the bucket. For a private bucket, see [how to set S3 credentials](docs/configuration.md#minimal-configuration).

```yaml
server:
  http: {addr: "127.0.0.1:8080"}
s3:
  endpoint: https://storage.yandexcloud.net
  region: ru-central1
sites:
  - hosts: [localhost]
    bucket: example-com
```

```sh
./dumbwaiter -check -config config.yaml
./dumbwaiter -config config.yaml
```

In another terminal, check that the process is ready and can read the object:

```sh
curl -fsS http://127.0.0.1:9090/readyz
curl -fsS -H 'Host: localhost' http://127.0.0.1:8080/
```

Neither `-check` nor `/readyz` checks S3 access. The second request should return the contents of `index.html`. The admin port (`9090`) has no authentication. Do not expose it to the Internet.

## [Documentation](docs/README.md)

- [Sites, S3 and limits](docs/configuration.md) · [YAML reference](config.example.yaml)
- [Kubernetes: Helm and Kustomize](docs/kubernetes.md) · [Verifying admin port isolation](docs/cni.md)
- [Docker Compose, systemd and certificates](docs/host.md)
- [Metrics](docs/metrics.md) · [Local stack without S3](docs/monitoring.md) · [Load testing with k6](docs/load-testing.md)
- [Builds, tests and releases](docs/development.md) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [License](LICENSE)
