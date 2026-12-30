# dumbwaiter metrics audit

English · [Русский](metrics-audit.ru.md)

[Metrics reference](../metrics.md) · [Local monitoring](../monitoring.md)

This audit covers the source code and live `/metrics` output from a local Linux
container. Baseline: `83a84a2` (0.3.0), plus the monitoring changes on this branch.
It is neither a load study nor a claim about production SLOs.

## Summary

The existing metrics are sufficient for RED diagnostics: request counters, latency,
streaming outcomes, throughput, in-flight requests, admission rejections, and S3
metrics. Configuration bounds most labels, and the histograms support PromQL.

**The current counters alone cannot support a reliable download success SLO**:
no single series combines HTTP status and outcome. HTTP latency does not separate
TTFB from body transfer time or distinguish response classes. Rejections indicate
saturation, but there is no way to calculate the percentage of admission slots in use.

This change fixed a confirmed gap in file descriptor (FD) metrics and added an external
probe that requests a known object through the local serving path. The semantics of
existing application metrics did not change. The remaining gaps require separate instrumentation.

## Sources in the code

- `internal/metrics/metrics.go` — all names, labels, buckets, and runtime metric exports.
- `internal/server/observe.go` — HTTP request start and end, status, bytes, outcome,
  access logging, and abort/panic handling.
- `internal/s3/client.go` — time to response headers, transport error classification,
  and a separate idle timeout for reading the body.
- `internal/proxy/handler.go` and `lookup.go` — admission, multiple lookups per
  HTTP request, AccessDenied masking, and streaming aborts.
- `internal/tlsstore/store.go` — expiration and reloads.
- `github.com/VictoriaMetrics/metrics v1.45.0` — the actual set of `go_*` and
  `process_*` metrics. Do not assume it matches client_golang.

## Inventory

`C` = counter, `G` = gauge, `H` = classic histogram. vmagent adds `job` and
`instance` to every scraped series; these are not application labels.

| Name (`dumbwaiter_` prefix) | Type, application labels | Interpretation / limitation |
|---|---|---|
| `http_requests_total` | C: listener, proto, host, method, code | Handler calls that ended, including errors and aborts; code=0 if no status was passed to the writer. Does not measure arrival rate for long requests |
| `http_request_duration_seconds` | H: listener, host | Entire handler including body transfer and flush, across all statuses and outcomes. Neither TTFB nor successful response latency |
| `http_response_bytes_total` | C: listener, host | Bytes accepted by the local writer, not proof of receipt by the client |
| `http_requests_in_flight` | G: listener | Current public requests, including those not yet admitted; not occupied slots |
| `http_response_outcomes_total` | C: listener, host, outcome | complete / canceled / write_error / aborted / panic, separate from status |
| `admission_rejected_total` | C: host, scope | Global or site-level rejection before contacting S3; both limits apply during streaming |
| `lookup_timeouts_total` | C: host | Overall budget for selecting an object, not the duration of a single S3 request |
| `s3_requests_total` | C: bucket, method, code | One HTTP request can trigger multiple S3 attempts; code=status or error/timeout/canceled |
| `s3_request_duration_seconds` | H: bucket, method | Time to headers (or error); excludes canceled requests. Does not include body read errors |
| `s3_access_denied_masked_total` | C: bucket | 403 AccessDenied → 404. Without ListBucket, a normal miss looks the same; not a standalone IAM alert |
| `tls_certificate_expiration_timestamp_seconds` | G: cert | NotAfter of the loaded certificate; `cert` is the configured path |
| `tls_certificate_reloads_total` | C: — | Successful certificate replacements |
| `tls_certificate_reload_errors_total` | C: — | Reload failed; the old certificate remains in use |
| `build_info` | G: version, goversion | 1; use the version to correlate observations with releases, not as a label on every metric |

Most application counters and histograms are **lazy**: no series exists until an event
occurs. In-flight gauges are created at startup for enabled listeners, and TLS counters
at TLS initialization. An empty TLS panel is therefore expected in an HTTP-only setup.

### Histograms

Finite buckets (seconds): `0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5,
5, 10, 30`, plus `+Inf`, `_count`, `_sum`: **15 series per label combination**.
These are classic `le` histograms, not `vmrange` or native histograms.

- Apply `rate()` to each series first, then sum the buckets while retaining
  `le`, then apply `histogram_quantile()`. Do not average p99s across replicas.
- If p99 falls in `+Inf`, the classic quantile calculation may return the 30s
  boundary. This is not a measurement of the long tail. Overview shows the fraction `>30s`.
- S3 p99 across multiple attempts is not equivalent to p99 for the entire response selection process.
- A latency SLO requires an agreed event, a threshold, and a bucket boundary exactly at
  that threshold. Do not use the current full-body histogram as a proxy for a TTFB SLO.

### Cardinality and privacy

Strengths:

- `host` is a configured alias or `unknown`, not an arbitrary client-supplied Host.
- HTTP `method` is GET/HEAD/OTHER; `proto` and `listener` also have bounded values.
- Labels do not include the path, query string, user-agent, remote IP, or object key.
- Bucket and cert come from configuration; outcome and scope come from fixed sets.

Limitations:

- The series count grows with aliases × listeners × statuses × replicas.
  Configuration bounds it, but there is no fixed global limit.
- Identical bucket names on different S3 endpoints currently merge into one series.
  Diagnosing multiple backends requires a stable, configured `backend_id`,
  not a URL containing credentials or an object key.
- Unlike the metric label, the access log contains the **raw** Host. Do not use it as
  a VictoriaLogs stream key. The stream keys here are service/environment/container_name.
- The unauthenticated `/metrics` endpoint exposes certificate paths, bucket names,
  and domains. You must restrict admin access at the network level.

## Confirmed issue and fix

### Missing FD utilization metrics

`Metrics.Handler()` called `vm.WriteProcessMetrics`, but in v1.45.0 that method
**does not** call `WriteFDMetrics`. The live `/metrics` output lacked both
`process_open_fds` and `process_max_fds`.

Fix: call `vm.WriteFDMetrics(w)` separately in the handler. The regression test
`TestHandlerExportsFileDescriptorMetrics` first reproduced the absence of both
series, then verified positive values and the absence of duplicate series on
Linux/macOS. FD collection enumerates descriptors on each scrape. If the FD count
is very high, monitor the cost using `scrape_duration_seconds`.

## Gaps and next steps for instrumentation

| Priority | Gap | What to add / acceptance criteria |
|---|---|---|
| P1 | No joint status × outcome classification | One completion counter with a bounded set of results (`success`, `http_error`, `transfer_error`, `canceled`, with an agreed classification policy) or bounded status_class + outcome. Count each request exactly once; test 200+abort, 502+complete, cancel, panic, code=0 |
| P1 | In-flight requests do not measure admission utilization | Gauges for occupied slots and capacity at global and site levels, with a stable site ID. Aliases must not duplicate a shared limit. Occupancy never exceeds capacity and returns to 0 after an abort |
| P1 | No client-facing TTFB or successful response latency | Measure time to response selection/start separately, with bounded outcome/status_class and agreed buckets. Keep body transfer time separate; test a slow upstream and a slow client |
| P1 for multiple endpoints | S3 bucket names are not unique across backends | Configured backend ID without secrets; test two identically named buckets on different endpoints |
| P2 | Causes of body transfer aborts are hard to distinguish | Use a bounded set: upstream read timeout / upstream read error / downstream write failure. Do not include error text in labels. Preserve compatibility with the existing outcome |
| P2 | No explicit check of the full expected TLS/probe inventory | Inventory of expected targets and missing-series alerts for specific backends/certificates; distinguish missing data from disabled TLS |
| P2 | No unique ID linking access and upstream events in logs | Request ID as a log field, not a metric label; define a trust policy for incoming IDs and redact sensitive paths |

Container quotas, disk saturation, and host network metrics are out of scope:
these belong to infrastructure collectors. Do not express CPU usage in cores as
a percentage of the container limit if the limit itself is unknown.

## What you can and cannot measure today

**You can measure:** the HTTP 5xx ratio, the fraction of transfers that did not
complete locally, the client cancellation ratio, S3 error/timeout rates, latency
from histograms, admission rejection rates, resource trends, and whether a known object is accessible.

**You cannot:** add the 5xx ratio and the failed-transfer ratio (they overlap),
subtract the sum from 1, and call it availability; treat complete as proof the client
received the bytes; count all 403/404 responses as S3 errors; treat a missing series
as zero; or equate readiness or `up=1` with user-facing availability.

Dashboards fall back to zero only relative to an existing total with matching
labels: `(errors or 0 * total) / (total > 0)`. This fills in a missing numerator
for a lazy counter without hiding a lack of traffic or scrapes. The dashboards do
not wrap the whole formula in `or vector(0)` or treat No data as healthy.

For a production SLO, first agree on eligible requests (GET/HEAD? unknown host?
4xx? canceled?), the definition of success, TTFB vs. full body, object size, the
evaluation window, and the target. Then add recording rules and multi-window
burn-rate alerts. Seven days of local retention cannot provide a 30-day SLO report.

## Implementation checks

- `make obs-check`: Compose, vmagent, Vector, vmalert, alert unit tests,
  and reproducibility of dashboard JSON.
- `make obs-smoke`: end-to-end responses, scraping, log ingestion with HTTP Host
  and status preserved, synthetic status and body checks, data source health,
  provisioning and execution of all dashboard queries, and zero/error/no-data semantics.
- `go test -race ./...`, `go vet ./...`, `make lint`: regression tests and existing
  checks for HTTP, streaming, and TLS instrumentation.
- The smoke test does not establish that all latency distributions are correct under load.
  Test TLS/HTTP3, admission saturation, and slow transfers separately.

## Rationale and sources

- [Google SRE: Monitoring Distributed Systems](https://sre.google/sre-book/monitoring-distributed-systems/):
  latency, traffic, errors, saturation; combine black-box and white-box monitoring
  and distinguish symptoms from causes.
- [SRE Workbook: Alerting on SLOs](https://sre.google/workbook/alerting-on-slos/):
  apply burn rate to a defined SLI/SLO, not an arbitrary p99 threshold.
- [Prometheus: Histograms and summaries](https://prometheus.io/docs/practices/histograms/):
  bucket aggregation and quantile limitations.
- [VictoriaLogs: Vector ingestion](https://docs.victoriametrics.com/victorialogs/data-ingestion/vector/):
  Elasticsearch sink, `_msg_field`, `_time_field`, low-cardinality stream keys.
- [VictoriaLogs: Grafana integration](https://docs.victoriametrics.com/victorialogs/integrations/grafana/):
  data source provisioning and LogsQL query types.
- `../cubic-root/compose.yaml` and `observability/` served as a local example of the
  structure. The example’s SLO and trace instrumentation were not carried over to a different domain.
