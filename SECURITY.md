# Security policy

English · [Русский](SECURITY.ru.md)

## Supported versions

dumbwaiter is below 1.0, so fixes land only in the latest release. Upgrade to it before reporting, if you can.

## Reporting a vulnerability

Please do not open a public issue. Report privately through GitHub instead: [Security → Report a vulnerability](https://github.com/jtprogru/dumbwaiter/security/advisories/new).

Include the version (`dumbwaiter -version`), the relevant part of the config with secrets removed, and the requests that reproduce the problem. A proof of concept helps a lot.

You should get a first reply within 7 days. Once a fix is released, the issue is published as a GitHub security advisory, with a CVE requested through GitHub, and you are credited unless you ask otherwise.

## Scope

In scope:

- reading objects outside the bucket and prefix configured for a host, or from another site's bucket;
- bypassing the `Host` routing, the `GET`/`HEAD` restriction or the configured response headers;
- leaking S3 credentials or signed requests to clients or logs;
- a crash, a hang or unbounded resource use triggered by a crafted request;
- problems with the release artifacts, their signatures or attestations.

Out of scope:

- bucket policies, credentials and TLS certificates configured by the operator;
- vulnerabilities in dependencies that the code does not reach, as reported by `govulncheck`;
- load that a CDN or rate limiter in front of the proxy is expected to absorb.

## Security contracts

Pull requests to `main` must pass **Security contracts** from GitHub Actions. Passing the coverage check does not satisfy this requirement.

To run the check locally, use `make check-security` with Go, Python 3, Helm and kubectl.

`scripts/security_gate.py` lists required package/test pairs. The check requires explicit passes in `go test -json`, rejects skips (including subtests), and propagates command failures. `make check-network-policies` requires both render tools. To diagnose a failure, run the named test with `go test -v -count=1 -run '^TestName$' ./internal/package` (set `REQUIRE_DEPLOY_TOOLS=1` for `./internal/deploytest`). Use only synthetic fixtures and review diagnostics privately.

| Contract | Representative tests in Security contracts |
| --- | --- |
| Host, methods and site isolation (SEC-03) | `TestServe/unknown_host`, `TestServe/post_rejected`, `TestSiteIsolation` |
| Response policy, credentials and config (SEC-01, SEC-02, SEC-05, TEST-04) | `TestGeneratedResponseHeaders`, `TestResponseHeadersOverHTTP`, `TestCredentialExpansion`, `TestHeaderSyntax`, `TestCLIStartup` |
| S3 boundaries, masking and logs (SEC-04a, SEC-04b) | `TestS3HeaderBoundaries`, `TestClientDoesNotFollowRedirects`, `TestAccessDeniedMeansNotFound`, `TestSecretsStayPrivate` |
| Admission, timeouts and transfers (TEST-03) | `TestAdmissionLimits`, `TestLookupBudgetAcrossFallbacks`, `TestTruncatedResponseAbortsEveryProtocol`, `TestShutdownDuringTransfer` |
| TLS and admin isolation (SEC-06, SEC-07) | `TestWatchRotation`, `TestAdminBoundaryFixtures`, `TestHelmNetworkPolicy`, `TestKustomizeNetworkPolicy` |

The race-test matrix runs the fuzz seeds (TEST-01); extended fuzzing is manual. `S3 compatibility (RustFS)` runs separately (TEST-02). Neither replaces govulncheck, CodeQL, zizmor or dependency review.

## Known limitations

- When dumbwaiter terminates HTTP/3, `server.read_header_timeout` (default: 10s) limits header reads on each request stream, not the request body or response transfer. `h3_max_incoming_streams` is a per-connection limit; assess HTTP/3 connection and incomplete-stream resource use in deployment load tests. Do not assume QUIC PING frames reset the HTTP/3 application idle timeout.
- The admin port (`/healthz`, `/readyz`, `/metrics`) has no authentication. The binary defaults to loopback. Container configurations explicitly bind it to `:9090`; Compose publishes it only on host loopback. The Helm NetworkPolicy is enabled by default and allows admin ingress only from `metricsFrom` (empty means no pod ingress). Kustomize allows the monitoring namespace. These policies require an enforcing CNI and can be widened by other policies; validate access in the target cluster.
- Global and per-site in-flight limits reject excess work with 503, and a shared lookup timeout bounds S3 fallback. They do not cap incoming connections or requests per second. Use edge rate limiting and restrict direct origin access. `directory_redirect: false` removes an optional S3 lookup per slashless miss; no built-in cache is provided.

## Verifying releases

Every archive, image and chart has a signed build provenance attestation, and the image and the chart are also signed with cosign. The commands are in the notes of each release.
