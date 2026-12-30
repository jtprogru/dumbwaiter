# Changelog

English · [Русский](CHANGELOG.ru.md)

Changes to dumbwaiter are grouped by version in the [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) format.
Before `1.0.0`, minor releases may include breaking changes. Dates are the publication dates on GitHub.
Each release heading links to the changes since the previous tag. For the first release, it links to the full history up to that tag.

## [Unreleased]

## [0.5.0] - 2026-12-30

**dumbwaiter 0.5.0** switches the container image to `scratch` and enforces the request header timeout on each HTTP/3 stream. Release archives now include both English and Russian documentation.

### Upgrading from 0.4.0

- **Breaking change for containers:** `scratch` has no `/etc/passwd` or `/etc/group`. Remove `docker run --user nonroot:nonroot` or `user: nonroot:nonroot` in Compose, or use `65532:65532` instead. The bundled Compose, Helm, and Kustomize configurations need no changes. Unlike the previous distroless image, the new image has no `/tmp` or time zone database. [PR #36](https://github.com/jtprogru/dumbwaiter/pull/36)
- The root CA bundle now comes from the Go build image. After upgrading, read a known object over HTTPS through the proxy from each S3 bucket. Neither `-check` nor `/readyz` contacts S3. For instructions on adding or replacing trusted CAs without rebuilding the image, see [Compose](docs/host.md#trusted-cas-for-s3) or [Kubernetes](docs/kubernetes.md#trusted-cas-for-s3). [PR #43](https://github.com/jtprogru/dumbwaiter/pull/43)

### Fixed

- When dumbwaiter terminates HTTP/3, `server.read_header_timeout` (default: 10 seconds) now limits how long each stream can take to send request headers. Incomplete headers reset only that stream. The connection stays usable and the timeout does not limit downloads. [PR #40](https://github.com/jtprogru/dumbwaiter/pull/40)

### Added

- `make test-integration-cni` checks admin port isolation for Helm and Kustomize in a disposable kind cluster with Cilium. Network policies are unchanged. The separate [cluster report](docs/reports/cni-2026-12-30.md) covers image `0.4.0`. [PR #41](https://github.com/jtprogru/dumbwaiter/pull/41)
- [Guides and reports](docs/README.md) are available in English by default and in Russian alongside them. CI checks local links and language pairs and warns about translation drift. [PR #42](https://github.com/jtprogru/dumbwaiter/pull/42)

### Changed

- Pinned Helm, Kustomize, and Compose to `0.5.0`. Docker builds reuse the Go module layer and compile without network access after downloading dependencies. [PR #35](https://github.com/jtprogru/dumbwaiter/pull/35)
- Updated AWS SDK for Go v2 `1.50.0 → 1.51.2`, smithy-go `1.30.1 → 1.32.0`, quic-go `0.66.0 → 0.67.0`, CodeQL Actions `4.39.5 → 4.39.7`, and the `golang:1.27` build image digest. (`cf6a13c`, `0c6bc1a`, `f7ef7bb`)
- Documented the required `Security contracts` check. Server tests now compare exact metric samples and report related series on failure. The `/metrics` format is unchanged. (`e4910e1`, `95719ac`)

## [0.4.0] - 2026-12-29

**dumbwaiter 0.4.0** adds a local monitoring stack and k6 load profiles. The proxy now validates configuration more strictly and no longer serves transient errors with the site's long cache lifetime.

### Security

**Two breaking changes when upgrading from 0.3.0.** In both cases, `-check` and normal startup report an error before opening any ports.

1. **S3 keys.** If `${VAR}` substitution leaves `access_key_id` or `secret_access_key` empty, the configuration is rejected. Previously, two empty variables could silently enable anonymous access. Validation covers `s3` and `sites[].s3`, including YAML aliases and merges. For SigV4, set both variables. For a public bucket, remove both fields: in Helm, set them to `null` in `config.s3`; in Compose, also remove both variables from `environment`. Two explicit `""` literals in YAML are still valid. Updated the Compose, Helm, and systemd examples. (`6f034d6`)
2. **Site headers.** In `sites[].headers`, remove `Content-Length`, `Transfer-Encoding`, and `Connection`: the HTTP server manages them. Keep only one occurrence of each name, ignoring case (`Cache-Control` and `cache-control` conflict). Fix invalid names and values, including line breaks introduced by variable substitution. Added a test that verifies the CLI fails before opening any ports. (`ad063b3`, `e5d300b`)

Before upgrading, run `dumbwaiter -check -config /etc/dumbwaiter/config.yaml` **using the new binary in the service's environment**. The check does not contact S3. After startup, check `/readyz` and read a known object from each bucket. For rollback, keep the previous image and a compatible configuration with keys set for private buckets.

### Fixed

- Once a site is selected, `502`, `503`, and `504` responses retain the configured HSTS, CSP, `X-Frame-Options`, and `Referrer-Policy` headers. The proxy sets `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`, plus `Retry-After: 1` when overloaded. Previously, a `502` could inherit a long `max-age`. Check your CDN rules: if you need CORS on error responses, for example, add it at the outer proxy. (`8566fdc`)
- Directory redirects and plain-text `404`, `412`, and `416` responses retain cache settings but not object metadata. A custom `404` page from S3 retains its content type, length, and encoding, but never gets `ETag`, `Last-Modified`, `Accept-Ranges`, or `Content-Range`, even from site settings. Unknown `Host` values, unsupported methods, and HTTPS redirects are still handled outside the site's configuration.
- `/metrics` now exports `process_open_fds` and `process_max_fds` so you can track how close the process is to its file descriptor limit. The collector enumerates descriptors on each scrape; watch `scrape_duration_seconds` on busy nodes. (`b95cc90`)

### Added

- Binary archives now include `CHANGELOG.md` with the release history and upgrade instructions going back to the first release. Pinned Helm, Kustomize, and Compose to `0.4.0`. [PR #31](https://github.com/jtprogru/dumbwaiter/pull/31) (`3581932`, `1537d12`)
- **Local monitoring** in `deploy/monitoring`: vmagent collects metrics and sends them to VictoriaMetrics, Vector sends logs to VictoriaLogs, and vmalert evaluates rules without sending notifications. A blackbox probe checks the status and contents of `/probe.txt` through the proxy. The stack uses nginx with test files instead of an external bucket, so it needs no S3 keys. Start it with `make obs-up`, check it with `make obs-smoke`, and stop it with `make obs-down`. (`76d26e4`)
- Grafana at `localhost:3333` is automatically provisioned with data sources and six dashboards: HTTP overview, S3, runtime/TLS, logs, monitoring health, and k6. Added a JSON generator, a [guide to the stack](https://github.com/jtprogru/dumbwaiter/tree/1d6eb705d1344f09436ff146238fda4721010f6f/deploy/monitoring), and a metrics audit explaining missing series and the limits of the measurements. (`1e84f75`, `b1dbe4f`)
- **k6 load testing** against the local stack: `make test-load` supports the `smoke`, `steady`, and `spike` profiles and the `LOAD_TIME_SCALE` setting. A separate command, `make obs-load-up`, starts a 72-hour profile with waves of 10 to 200 requests/s. The regular `obs-up` generates no load. CI checks the profiles, histogram delivery, dashboard queries, metrics, logs, and alerting rules. [PR #13](https://github.com/jtprogru/dumbwaiter/pull/13) (`8e92472`, `793d466`, `1d6eb70`)
- Site isolation tests cover routing, bucket and key separation, header filtering, refusal to follow S3 redirects, and the absence of secrets in output. `make test-integration-s3` checks signed `GET` and `HEAD` requests, access denial, and access to another user's objects on a disposable RustFS instance with two users. (`9608166`, `70c214f`, `0938264`, `c1ee733`)
- Added tests for TLS certificate rotation and recovery, CLI startup errors, resource cleanup, and completion of active transfers over HTTP/1.1, HTTP/2, and HTTP/3. Fuzzing covers YAML, `Host` normalization, site paths, object URLs, and metric label escaping. (`c6a325e`, `f93be77`, `caaeb7b`, `9df5e58`)
- `make check-security` checks required scenarios independently of coverage and fails if tests are skipped. Expanded checks for admin port exposure in rendered Helm and Kustomize manifests. CI runs security and RustFS compatibility checks separately. [PR #27](https://github.com/jtprogru/dumbwaiter/pull/27) (`709cf8c`, `69e4e11`, `96e5ba3`)

### Changed

- `make test-race` uses tests from all packages to measure coverage of the local dependencies of `cmd/dumbwaiter`, including `main`. `make check-coverage` counts each block once. CI on Linux with stable Go requires coverage of at least **85%** of executable statements; the profile is saved even if coverage falls below the threshold. The HTTP metrics test now waits for counters to be published after the response buffer is flushed. [PR #28](https://github.com/jtprogru/dumbwaiter/pull/28) (`ddfe944`, `945378a`, `903ab89`, `82b0d49`)
- Updated VictoriaMetrics/metrics `1.45.0 → 1.45.1`, AWS SDK for Go v2 `1.47.8 → 1.50.0`, quic-go `0.65.0 → 0.66.0`, `x/net 0.62.0 → 0.65.0`, and the transitive dependencies smithy-go, `x/crypto`, `x/sys`, and `x/text`. [PR #22](https://github.com/jtprogru/dumbwaiter/pull/22) (`b4e2b20`, `f12b7a2`)
- Updated Caddy in Compose `2.11.8-alpine → 2.11.9-alpine` and the digest of the `golang:1.27` build image in the Dockerfile. [PR #14](https://github.com/jtprogru/dumbwaiter/pull/14), [PR #15](https://github.com/jtprogru/dumbwaiter/pull/15) (`8c95b3b`, `51030a5`, `ca7dfda`, `5f69a78`)
- Updated GitHub Actions for installing Go, Helm, Syft, and cosign, checking PR titles, and running Scorecard, CodeQL, zizmor, and Dependency Review. [PR #20](https://github.com/jtprogru/dumbwaiter/pull/20) (`8dca6ee`, `3cd870d`)

## [0.3.0] - 2026-11-18

[GitHub release](https://github.com/jtprogru/dumbwaiter/releases/tag/v0.3.0) · [PR #11](https://github.com/jtprogru/dumbwaiter/pull/11) (`0deb147`)

### Security

- **Breaking:** The default `server.admin.addr` changed from `:9090` to `127.0.0.1:9090`. Remote `/healthz` and `/readyz` checks and `/metrics` scraping require an explicit address. The bundled container configurations set `:9090`, and Compose publishes the port on the host's loopback interface. The admin interface has no authentication: restrict network access. `server.write_idle_timeout` limits the time spent writing short admin responses. (`a134544`)
- **Breaking:** Helm enables NetworkPolicy by default. An empty `networkPolicy.metricsFrom` no longer grants all pods access to the admin port. Specify selectors for the metrics collector; PodMonitor, VMPodScrape, and annotations do not open the port on their own. Verify that your CNI enforces the policy. Helm allows UDP on the HTTPS port only when HTTP/3 is enabled; Kustomize allows it in the TLS overlay. Added `make check-network-policies` to CI. (`27f1868`)
- Clarified HTTP/3 limitations and the meaning of a masked `403 AccessDenied`: it can indicate either a missing object when the caller lacks `ListBucket` permission or a loss of access. To check access, use an object known to exist. Added tests to verify that quotation marks and control characters cannot create spurious entries in JSON or text logs. (`3933bfc`, `0ff88e4`)

### Added

- The global `server.max_in_flight` (256) and `sites[].max_in_flight` (64 per site across all aliases) limit concurrent work across all public ports. Zero selects the default; negative values are invalid. When a limit is reached, the proxy immediately returns `503`, `Retry-After: 1`, and `Cache-Control: no-store` without queuing the request or contacting S3. These limits do not cap connections or requests per second. (`c42719a`)
- `sites[].lookup_timeout` (30 s) sets a single time budget for looking up the object, directory index, SPA fallback, and 404 page. When it expires, the proxy cancels the S3 request and returns `504` with `no-store`. The timer stops once a response is selected. `directory_redirect: false` disables the extra `HEAD` for paths without a trailing `/` but preserves directory indexes for paths with a trailing slash. Fallbacks no longer request the original key a second time.
- The `dumbwaiter_admission_rejected_total`, `dumbwaiter_lookup_timeouts_total`, and `dumbwaiter_http_response_outcomes_total` metrics distinguish overload, lookup timeouts, and transfer outcomes. The access log now includes an `outcome` field: `complete`, `canceled`, `write_error`, `aborted`, or `panic`. A successful HTTP status alone does not confirm that the entire file was transferred.
- `scripts/loadtest.js` lets you set a constant `GET`/`HEAD` request rate, path, Host, Range, ETag, protocol, status, and latency thresholds. `GRACEFUL_STOP` defaults to `REQUEST_TIMEOUT`. Empty runs, dropped iterations, and incomplete iterations fail validation. `make check-loadtest` reproduces these cases locally. (`9b332f8`, `bf56472`)

### Fixed

- `s3.read_timeout` limits only active body reads. Waiting for a slow client between reads does not count against the budget. The body is no longer closed twice if a read completes just as the timer fires. (`05ec2de`)
- If a stream breaks after the headers have been sent, the proxy closes the HTTP/1 connection or resets the HTTP/2–3 stream instead of marking a partial response as complete. Metrics and the access log now also account for aborts and panics. (`1da80fa`)
- A request counts against the concurrency limit until writes and buffer flushes finish, including any wait for the HTTP/2 flow control window. Waiting for S3 data does not count against the write timeout. HTTP/1 requests with a declared body receive `Connection: close`. Added checks for slow clients and pauses between chunks. `x/net` is now a direct dependency. (`1af6f80`)

### Changed

- Pinned the Helm chart, application, and Kustomize and Compose images to `0.3.0`. [PR #12](https://github.com/jtprogru/dumbwaiter/pull/12) (`c660dab`, `83a84a2`)

## [0.2.0] - 2026-11-17

[GitHub release](https://github.com/jtprogru/dumbwaiter/releases/tag/v0.2.0) · [PR #9](https://github.com/jtprogru/dumbwaiter/pull/9) (`5d733a4`)

### Security

- `server.read_timeout` (30 s) now limits the time to read the entire request, including draining the body. `server.write_idle_timeout` (30 s) resets before each write, so a stalled client cannot hold resources indefinitely and a long download that keeps making progress is not cut off by an overall time limit.
- `s3.read_timeout` (30 s) now limits the wait for data after receiving S3 headers. Previously, `s3.timeout` limited only the wait for headers. The behavior for slow clients was refined in `0.3.0`.
- The `server.https` section now includes `h3_idle_timeout` (30 s), `h3_handshake_idle_timeout` (5 s), and `h3_max_incoming_streams` (100 per connection). These settings do not provide a separate HTTP/3 header read timeout. Added tests for QUIC, a stalled request body, stalled reads, and slow transfers that keep making progress.
- Site responses now include `X-Content-Type-Options: nosniff` by default, with an option to override it. When the proxy returns `404` to mask an S3 `403 AccessDenied`, it now logs the event at the `warn` level and increments `dumbwaiter_s3_access_denied_masked_total`.
- Added an optional NetworkPolicy in Helm with `metricsFrom` for the admin port and a policy in Kustomize allowing access from the `monitoring` namespace. Updated the configuration reference, README, and description of limitations in SECURITY.md.
- Updated `x/net 0.61.0 → 0.62.0` and `x/crypto 0.58.0 → 0.59.0` based on the govulncheck report. Allowed the Go patent grant in Dependency Review.

### Fixed

- `tlsstore.Watch` no longer panics when the certificate reload interval is zero or negative.

### Changed

- Updated AWS SDK for Go v2 from `1.47.4` to `1.47.5` and YAML v3 from `3.0.5` to `3.0.6`. [PR #3](https://github.com/jtprogru/dumbwaiter/pull/3) (`45fed6a`, `2f487b8`)
- Updated Caddy in Compose `2.11.7-alpine → 2.11.8-alpine`. [PR #6](https://github.com/jtprogru/dumbwaiter/pull/6) (`cb14860`, `8f803a3`)
- Updated VictoriaMetrics/metrics `1.44.1 → 1.45.0`, AWS SDK for Go v2 `1.47.5 → 1.47.8`, and quic-go `0.64.1 → 0.65.0`. This release also updated smithy-go, `x/sys`, and `x/text`. [PR #7](https://github.com/jtprogru/dumbwaiter/pull/7) (`0382e54`, `e4253e0`)
- Updated GitHub Actions for checking PR titles, Docker Login, cosign, CodeQL, and zizmor. [PR #8](https://github.com/jtprogru/dumbwaiter/pull/8) (`6a0b120`, `b75272f`)
- Pinned Helm, Kustomize, and Compose to `0.2.0`. [PR #10](https://github.com/jtprogru/dumbwaiter/pull/10) (`98752bd`)

## [0.1.0] - 2026-10-26

[First GitHub release](https://github.com/jtprogru/dumbwaiter/releases/tag/v0.1.0). dumbwaiter serves static sites from S3-compatible storage without a local cache.

### Added

- Go module, file exclusion rules, and strict YAML validation with `${VAR}` substitution. Unknown fields and missing variables prevent startup. The CLI accepts `-config`, `-check`, and `-version`. Supports JSON and text logs; request logging can be disabled. (`9124d32`, `929c3c4`, `348e94b`)
- Read-only S3 client with anonymous access or SigV4 signing, path-style and virtual-hosted addressing, and shared storage or per-site settings. The client does not automatically follow S3 redirects. (`3aeb3b0`)
- Routing by `Host` with per-site aliases, bucket, and prefix. Supports `GET` and `HEAD`; other methods return `405`. Added directory indexes, redirects to paths with a trailing slash, an SPA fallback for extensionless paths, and a custom `404` page. (`61dfd2a`)
- The proxy forwards Range and conditional requests to S3, returns `206`, `304`, `412`, and `416`, preserves object encoding, and infers the MIME type from the extension when needed. Site settings take precedence over allowed S3 headers. `AccessDenied` is masked as `404`; storage errors can result in `502`.
- HTTP, HTTPS, HTTP/2, HTTP/3 with `Alt-Svc`, a separate admin port with `/healthz` and `/readyz`, and graceful shutdown on `SIGINT` and `SIGTERM`. TLS certificate selection by SNI and file reloading without a restart. (`eb13697`, `b63a1ac`)
- Prometheus registry and `/metrics` on the admin port: build version, active requests, HTTP request counts and durations, response sizes, S3 requests and latency, certificate expiration and reload results. Documented how to collect and interpret metrics. (`3e16e25`, `72228cc`, `d7d5e58`, `8af609b`, `37396e4`)
- Helm chart with support for Ingress, Gateway API, TLS, HPA, and PDB. Added PodMonitor, VMPodScrape, and annotations for metrics scraping. Kustomize includes base manifests and `gateway`, `ingress`, and `tls` variants. (`a177f1a`, `d72378a`, `a3b49f4`)
- Docker Compose with Caddy or TLS in the proxy itself, a systemd unit and example configurations, a system user, a Certbot certificate renewal hook, and UDP buffer settings for QUIC. (`95435bc`, `7046d69`, `7cec405`)
- README with a configuration reference and deployment instructions, and the Apache 2.0 license. (`bd3d02d`, `77be0dd`)
- Makefile, multi-stage build for the distroless image, golangci-lint, and `fmt-check` and `tidy-check` checks. `make set-version` synchronizes versions across Helm, Kustomize, and Compose. Only Git tags retain the `v` prefix. (`c37c92b`, `c9381d6`, `3a1b60f`, `1a12af2`)
- On each tag, GoReleaser and GitHub Actions build Linux and macOS archives for amd64/arm64, generate checksums and an SBOM, and publish the image and Helm chart to GHCR. Added artifact provenance attestations and cosign signatures for the image and chart. Documented the release process. (`a2f22e5`, `b1a3273`, `5659186`)
- CI runs linters and tests and checks configurations, manifests, and the image. The release workflow reuses CI from the same repository. Added PR title checks against Conventional Commits and enabled Dependabot. [PR #1](https://github.com/jtprogru/dumbwaiter/pull/1) (`2d2bf02`, `e414eb5`, `1c48a92`, `37276ef`, `1e2d380`)

### Security

- Configured CodeQL, govulncheck, zizmor, Dependency Review, and OpenSSF Scorecard. (`3c2653e`, `1a7a931`)
- Pinned base images by digest. Added a security policy with instructions for reporting vulnerabilities. [PR #2](https://github.com/jtprogru/dumbwaiter/pull/2) (`df63a06`, `9a143fa`, `7662cb7`)

[Unreleased]: https://github.com/jtprogru/dumbwaiter/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/jtprogru/dumbwaiter/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/jtprogru/dumbwaiter/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/jtprogru/dumbwaiter/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/jtprogru/dumbwaiter/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/jtprogru/dumbwaiter/commits/v0.1.0
