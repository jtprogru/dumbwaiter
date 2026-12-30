# Prometheus metrics

English · [Русский](metrics.ru.md)

[Documentation](README.md)

`GET /metrics` on the admin port serves metrics in the Prometheus text format, which VictoriaMetrics and vmagent can also read. The histograms are classic histograms with `le` buckets, so `histogram_quantile` works in both PromQL and MetricsQL. By default, the admin listener binds to `127.0.0.1:9090`; systemd uses the same address. The container configurations explicitly set `:9090`: Compose publishes this port only on the host’s loopback interface, and Kubernetes protects it with a NetworkPolicy. Short admin responses have an absolute write timeout equal to `server.write_idle_timeout`.

The admin port has no authentication, and `/metrics` exposes the configured domains and bucket names. In Helm, the policy is enabled by default and allows admin access only from sources listed in `metricsFrom`; an empty list allows no one. The Kustomize base allows the `monitoring` namespace. Kubelet probes from the pod’s node retain access. If the policy is disabled or the CNI does not support it, the admin port remains accessible via the pod IP.

When upgrading an existing installation, add `metricsFrom` with selectors for your scraper to your Helm values. If you use your own container configuration, explicitly set `server.admin.addr: ":9090"` and restrict network access. The default binding has changed from all interfaces to loopback. The supplied Compose and Kubernetes configurations already account for this change.

## Metrics reference

| Metric | Type | Labels | What it measures |
|---|---|---|---|
| `dumbwaiter_http_requests_total` | counter | `listener`, `proto`, `host`, `method`, `code` | Requests to public listeners |
| `dumbwaiter_http_request_duration_seconds` | histogram | `listener`, `host` | Response time including body transfer |
| `dumbwaiter_http_response_bytes_total` | counter | `listener`, `host` | Response body bytes sent |
| `dumbwaiter_http_requests_in_flight` | gauge | `listener` | Requests being processed, including ongoing downloads |
| `dumbwaiter_admission_rejected_total` | counter | `host`, `scope` | Rejections before contacting S3; `scope`: `global` or `site` |
| `dumbwaiter_lookup_timeouts_total` | counter | `host` | Times the overall object lookup budget was exceeded |
| `dumbwaiter_s3_requests_total` | counter | `bucket`, `method`, `code` | Requests to S3 |
| `dumbwaiter_s3_access_denied_masked_total` | counter | `bucket` | S3 `403 AccessDenied` responses returned to the client as `404` |
| `dumbwaiter_http_response_outcomes_total` | counter | `listener`, `host`, `outcome` | How the transfer ended locally, regardless of HTTP status |
| `dumbwaiter_s3_request_duration_seconds` | histogram | `bucket`, `method` | Time until S3 response headers arrive |
| `dumbwaiter_tls_certificate_expiration_timestamp_seconds` | gauge | `cert` | Loaded certificate’s `NotAfter` in Unix time |
| `dumbwaiter_tls_certificate_reloads_total` | counter | | Reloads that replaced the certificates |
| `dumbwaiter_tls_certificate_reload_errors_total` | counter | | Failed reloads that left the proxy using the old certificates |
| `dumbwaiter_build_info` | gauge | `version`, `goversion` | Always 1 |

The endpoint also exposes `go_*` and `process_*` metrics from VictoriaMetrics/metrics, including a separate
file descriptor collector (`process_open_fds`, `process_max_fds`) on supported operating systems.

The possible values of `outcome` are `complete`, `aborted`, `write_error`, `canceled`, and `panic`. `aborted` means the response was explicitly aborted, for example after an error reading the S3 response body. `write_error` indicates a detected write, deadline, or flush error. Request context cancellation takes precedence and counts as `canceled`. `complete` means the handler and flush finished without a detected error, not that the client received the data. Metrics and access logs are recorded even on abort or panic. HTTP `code=0` means no status was passed to the underlying writer. A `200` may already have been sent when a transfer fails, so the HTTP 5xx ratio alone cannot tell you whether downloads succeeded.

The possible values of `listener` are `http`, `https`, and `http3`; those of `proto` are `HTTP/1`, `HTTP/2`, and `HTTP/3`; and those of `method` are `GET`, `HEAD`, and `OTHER`. Only configured hosts appear in `host`. Requests with any other `Host` are labeled `unknown` to prevent scanners using made-up domains from inflating the series count. For S3, `code` is the response status or, if there was no response, `error`, `timeout`, or `canceled`. `canceled` means the client disconnected before S3 responded. These requests are counted but excluded from the histogram. Exhausting the lookup budget counts as `timeout`. This can result from several consecutive lookups rather than a single slow S3 request.

`dumbwaiter_http_request_duration_seconds` measures the entire response, so serving a large file to a slow client extends the latency tail. For storage latency itself, use `dumbwaiter_s3_request_duration_seconds`. A `502` in `dumbwaiter_http_requests_total` almost always indicates an S3 problem. The log contains details, including the S3 error code.

`dumbwaiter_s3_access_denied_masked_total` cannot distinguish a normal miss from a loss of permissions: without `s3:ListBucket`, a missing key also returns `403 AccessDenied`. A scanner crawling the site can drive this metric up. To detect access problems, use an external synthetic probe for a known object: send a GET for a specific file without SPA or custom 404 fallback, then verify the status and expected content. Check each critical backend. Do not use this probe for liveness, or an S3 outage could restart every replica. For HEAD requests, S3 does not return an XML error code, making 403 classification even less precise.

## Scraping in Kubernetes

Before connecting a scraper, [allow access to the admin port](kubernetes.md#metrics-access) and [verify the NetworkPolicy](cni.md). Then choose one of these Helm flags:

- `metrics.podMonitor.enabled` creates a `PodMonitor` for Prometheus Operator. By default, VictoriaMetrics Operator automatically converts it to a `VMPodScrape` if the `monitoring.coreos.com` CRDs are installed in the cluster.
- `metrics.vmPodScrape.enabled` creates a `VMPodScrape` for VictoriaMetrics Operator without requiring the Prometheus CRDs.
- `metrics.scrapeAnnotations` adds the `prometheus.io/scrape`, `port`, and `path` annotations to pods for annotation-based scraping.

The Kustomize manifests do not include a scrape resource. Here is an example `PodMonitor`:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: dumbwaiter
spec:
  podMetricsEndpoints:
    - port: admin
      path: /metrics
  selector:
    matchLabels:
      app.kubernetes.io/name: dumbwaiter
```

## PromQL examples

```promql
# 5xx ratio by host
sum by (host) (rate(dumbwaiter_http_requests_total{code=~"5.."}[5m]))
  / sum by (host) (rate(dumbwaiter_http_requests_total[5m]))

# p99 S3 latency by bucket
histogram_quantile(0.99, sum by (bucket, le) (rate(dumbwaiter_s3_request_duration_seconds_bucket[5m])))

# Certificate expires in less than 14 days
dumbwaiter_tls_certificate_expiration_timestamp_seconds - time() < 14 * 86400

# Informational signal: masked 403s, not a standalone IAM alert
sum by (bucket) (rate(dumbwaiter_s3_access_denied_masked_total[5m])) > 0
```

See also: [local monitoring](monitoring.md) and [metrics audit and SLO limitations](reports/metrics-audit.md).
