# Builds, tests and releases

English · [Русский](development.ru.md)

[Documentation](README.md)

Run commands from the repository root. Building requires Go 1.26 or later and GNU Make. Regular Go tests do not require Docker.

## Building

Run `make` without arguments to list all targets. The main ones are:

```bash
make build          # write the binary to ./dist
make ci             # golangci-lint + tests with -race, before pushing
make check-docs     # page pairs and local links (Python 3, Pandoc)
make check-security # required scenarios independent of coverage (Python 3, Helm, kubectl)
make ci-full        # also gofmt, go mod tidy, govulncheck, config checks, overlay rendering, helm-lint and compose-config
make helm-lint      # helm lint on the chart and dumbwaiter -check on the rendered config
make compose-config # docker compose config for both setups
make docker-build   # image ghcr.io/jtprogru/dumbwaiter:<git describe without v>
```

Make installs pinned versions of golangci-lint and govulncheck in `./bin` on first use. The Makefile works with GNU Make 3.81 on macOS.

The application uses AWS SDK for Go v2 for SigV4 signing, quic-go for HTTP/3, YAML for configuration, VictoriaMetrics/metrics for metrics and x/net for HTTP header validation.

The binary (`-version` and the `dumbwaiter_build_info` metric), image, chart version and `appVersion`, archives and release title all use the same version without `v`. Only the Git tag (`v1.2.0`) carries the `v`, as required by Go modules. Helm also disallows `v` in chart versions: it fails SemVer2 validation, and Helm cannot find that version without an explicit `--version`.

Dependabot updates the digest pin for the `golang:1.27` build image. Only `/dumbwaiter` and `/etc/ssl/certs/ca-certificates.crt` make it into the final `scratch` image. To pick up a new CA bundle, update the digest and rebuild dumbwaiter. The process runs as `65532:65532` without `/etc/passwd` or `/etc/group`. The image has no `/tmp` or time zone database. The container runtime supplies `/etc/resolv.conf` and `/etc/hosts`. Ports: 8080 (HTTP), 8443/TCP and 8443/UDP (HTTPS and HTTP/3), 9090 (admin).

On both architectures, CI runs `bash scripts/test-image.sh` against the built image (`IMAGE` and `VERSION`). It checks that an untrusted CA causes a failure and that the proxy can read an object from a local RustFS instance over HTTPS with `SSL_CERT_FILE` set.

## Bilingual documentation

Update both versions of a page in the same PR. Keep the English text in `name.md` and the Russian translation alongside it in `name.ru.md`. Immediately below the first heading, add `English · [Русский](name.ru.md)` or `[English](name.md) · Русский`. Only this switch changes the language. All other links must stay in the same language. Use paths relative to the current file and fragments based on the destination page's headings. For a section on the current page, use `#fragment`. Shared files such as `LICENSE` have no translation.

Run `make check-docs` (also part of `make ci-full`). It requires Git, Python 3 and Pandoc with `gfm+sourcepos` support. The check runs offline, excludes `plans/` and verifies structure, not translation accuracy. To check an unpacked release, run `python3 scripts/check_docs.py --archive /path/to/unpacked-release` with the directory containing `README.md`.

The PR's CI summary warns when only one version changed between the merge base and the PR branch's HEAD. Reviewers should request a matching translation or confirm that the edit affects only one language, such as a typo fix. The warning itself does not block the PR.

## Integration checks

- [NetworkPolicy](cni.md): `make check-network-policies` checks rendered manifests; `make test-integration-cni` creates a disposable kind cluster with Cilium.
- [Monitoring](monitoring.md): `make obs-check`, `make obs-up`, `make obs-smoke`, `make obs-down`.
- [Load testing](load-testing.md): `make obs-load-check` against the running stack.
- [Security contracts](../SECURITY.md#security-contracts): `make check-security`.

## S3 integration

`make test-integration-s3` requires local Docker, Bash, curl and OpenSSL. The separate `S3 compatibility (RustFS)` job runs the same check. Regular Go tests do not require Docker. The script starts RustFS 1.1.0 pinned by digest on a random loopback port, creates two buckets and removes the container and its data on exit. It uses a separate account and the built-in `rc` for setup. Each site gets only `s3:GetObject` on `public/*` in its own bucket. No AWS profile is used.

With `path_style: true`, the test covers SigV4, site isolation, a key containing a space and Unicode, `Range`, `ETag` and `304`. Without `s3:ListBucket`, both a missing object and a denied read produce the following results:

| Method | RustFS 1.1.0 | Public response |
| --- | --- | --- |
| GET | 403, with body | 404, `not found` |
| HEAD | 403, no body | 404, no body |

These results are specific to this setup, not a guarantee for AWS S3 or other IAM policies. Storage may return `404` for a missing key. RustFS also rejects invalid signatures with `403`; the proxy does not disguise an explicit XML signature error as a missing object.

## Fuzz tests

`go test ./...` runs the seed corpus. For extended fuzzing, run each target separately outside the fast PR job:

```bash
go test ./internal/config  -run '^$' -fuzz '^FuzzNormalizeHost$' -fuzztime=30s
go test ./internal/config  -run '^$' -fuzz '^FuzzParseConfig$'   -fuzztime=30s
go test ./internal/proxy   -run '^$' -fuzz '^FuzzSitePath$'      -fuzztime=30s
go test ./internal/s3      -run '^$' -fuzz '^FuzzObjectURL$'     -fuzztime=30s
go test ./internal/metrics -run '^$' -fuzz '^FuzzSeriesLabel$'   -fuzztime=30s
```

The targets do not start the service or contact S3. YAML tests allow only the synthetic `DUMBWAITER_FUZZ_BUCKET` variable. Before committing a regression case from `testdata/fuzz`, check that it contains no sensitive data.

## Binary code coverage

```bash
make test-race GOTEST_FLAGS= && make check-coverage
go tool cover -func=cover.out
```

`go list -deps ./cmd/dumbwaiter` identifies packages in the main module, including `main`. With `-coverpkg`, calls from all Go tests in `./...` count toward coverage, even for packages without their own tests. The denominator excludes third-party modules and test helpers. The profile does not include code that runs in separate processes started by CLI tests.

CI enforces an **85%** threshold in `Test (ubuntu-latest, Go stable)` after tests pass. `make check-coverage` requires Python 3 and reads the existing profile. It counts duplicate blocks across test packages once: execution in any package is enough. The check uses statement counts without rounding: 17 out of 20 passes, but 8499 out of 10000 fails even though `go tool cover` displays 85.0%. Empty, missing or corrupt profiles fail the check.

On failure, see the job summary and the `coverage` artifact. To check a downloaded profile, run `make check-coverage COVERPROFILE=/path/to/cover.out`. This check does not replace `make check-security`.

At `3cd870d`, the old method measured 79.2% and the new one 86.8% (652 of 751). After #27 merged at `96e5ba3`, Linux/arm64 with Go 1.27.5 reached 714 of 798 (89.47%). Before changing the threshold, repeat the measurements on the latest `main` on Linux. Justify the change to `THRESHOLD` in `scripts/coverage_gate.py` in a separate PR with updated boundary tests and documentation. Do not exclude packages from the binary's coverage just to pass CI.

## Releases

The [changelog and upgrade instructions](../CHANGELOG.md) cover every release since `0.1.0`.

A `vX.Y.Z` tag on a commit from `main` triggers `.github/workflows/release.yaml`. Before tagging, run `make set-version VERSION=X.Y.Z` to set the version in the repository files. Otherwise the workflow warns, but the artifacts still use the tag version. CI runs on the tag first (without the separate kind test). The workflow then publishes binary archives for Linux and Darwin, the `ghcr.io/jtprogru/dumbwaiter:X.Y.Z` image for amd64 and arm64, and version `X.Y.Z` of the `oci://ghcr.io/jtprogru/charts/dumbwaiter` chart. Release notes come from the annotated tag message. Without one, GoReleaser generates them from commits. The workflow creates the release automatically.

Each artifact has a signed provenance attestation. The image and chart also have cosign signatures. See each release's notes for verification commands.
