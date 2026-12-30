# Local monitoring

English · [Русский](monitoring.ru.md)

[Documentation](README.md)

The local stack runs vmagent → VictoriaMetrics, Vector → VictoriaLogs, Grafana
and vmalert. It builds the application from the current checkout and leaves
production configurations in `deploy/compose` unchanged.

**Use only on a trusted machine:** Vector can access the Docker API through the socket even when you mount it with `:ro`. See [limitations](#security-storage-and-limitations).

## Start the stack

You need Docker Engine or Docker Desktop with Compose v2, Python 3 and `make`.
You need internet access to pull images and start Grafana for the first time:
Grafana installs a pinned version of the Logs data source plugin synchronously.
The `obs-*` targets build the application inside Docker, so you don't need a
separate Go installation.

From the repository root:

```sh
make obs-check  # Validate Compose, vmagent, Vector and vmalert; run alert unit tests
make obs-up     # Build the application and start the stack
make obs-smoke  # Wait for readiness and check the entire data path
```

| Service | URL | Purpose |
|---|---|---|
| Grafana | http://localhost:3333 | `admin` / `admin`, `dumbwaiter` folder |
| dumbwaiter | http://localhost:8080 | Local site; Host must be `localhost` |
| Admin | http://localhost:9090/metrics | Metrics, `/healthz`, `/readyz` |
| VictoriaMetrics | http://localhost:8428/vmui | MetricsQL / PromQL |
| vmagent | http://localhost:8429/targets | Scrape target status |
| VictoriaLogs | http://localhost:9428/select/vmui | LogsQL |
| vmalert | http://localhost:8880 | Pending/firing alerts; **no notifications are sent** |

If another project is using these ports, export the overrides **before running either command**:

```sh
export APP_PORT=18080 ADMIN_PORT=19090 GRAFANA_PORT=13333
export VM_PORT=18428 VMAGENT_PORT=18429 VL_PORT=19428 VMALERT_PORT=18880
export GRAFANA_ADMIN_USER=admin GRAFANA_ADMIN_PASSWORD='local-test-password'
make obs-up
make obs-smoke
```

The smoke test script uses exported variables and does not read `.env`.
Changing the Grafana admin password in the environment does not update the
password in an existing database on the volume. Change it in Grafana or use
the previous credentials.

## What's running

```text
client / blackbox ──> dumbwaiter ──> nginx fixture (anonymous GET/HEAD)
                         │
                         ├── /metrics ──> vmagent ──> VictoriaMetrics <── vmalert
                         └── stdout ──> Vector ──> VictoriaLogs
                                                       ↑
                               Grafana queries both storages
```

`fixture` is a static HTTP server with path-style URLs like `/demo/key`, **not S3**.
It has no IAM, SigV4, XML AccessDenied responses or realistic storage behavior.
It lets you generate reproducible metrics and logs right away without secrets
or external buckets. The upstream returns 503 for `/upstream-error.txt`, which
dumbwaiter turns into 502. Production application settings are unaffected.

Every 15 seconds, Blackbox sends a GET request to `/probe.txt` through the public
listener and checks for `200` and an exact content match. There is no SPA or
custom 404 fallback. This tests the local proxy → fixture path, **not internet
reachability or SLO compliance**. HTTP/S3 counters include these requests. In
the local configuration, the host `dumbwaiter` distinguishes them from manual
requests with the host `localhost`.

## Dashboards

| Dashboard | What to look for |
|---|---|
| Overview / RED | Traffic, 5xx responses, aborted requests, high end-to-end latency and admission rejections |
| S3 dependency | Time to response headers, timeouts, misses and masked AccessDenied errors |
| Runtime / TLS | CPU in cores, RSS/heap, goroutines, FD utilization, GC and certificate expiry |
| Logs | What happened to a request: status, outcome, path, duration_ms; log delivery errors |
| Monitoring health | Scraper, storage and rule health; growing queues and increasing log loss |
| Load test / k6 | Achieved vs target RPS, client/server differences, sources of latency and saturation |

Dashboard links preserve the time range and shared variables. HTTP panels filter
by instance/host/listener, S3 panels by instance/bucket. Panels explicitly note
missing labels: for example, admission has no listener and in-flight has no host.
Logs and Monitoring health cover the entire local stack. In Logs, expand a row
to see its structured fields. For custom filters, use Explore with the
VictoriaLogs data source:

```text
{service="dumbwaiter",environment="local"} status:="502"
{service="dumbwaiter",environment="local"} outcome:in("aborted", "write_error", "panic")
{service="dumbwaiter",environment="local"} path:="/probe.txt"
```

**An empty panel does not mean zero:** lazy counters appear after the first
event, plain HTTP produces no TLS metrics, and a quantile is undefined without
observations. The error rate is zero when there is traffic but no errors.
Neither missing telemetry nor a lack of traffic counts as “100% success.”
HTTP latency includes body transfer, and `200` does not guarantee that the
transfer succeeded. See the [metrics audit](reports/metrics-audit.md).

`scripts/monitoring-dashboards.py` generates the dashboard JSON, which is checked into Git:

```sh
make obs-dashboards  # Run after changing the generator
make obs-check      # Also checks that the JSON is up to date
```

Grafana uses its built-in Prometheus data source for VictoriaMetrics (no extra
metrics plugin). LogsQL requires the pinned VictoriaLogs plugin. Grafana picks
up JSON changes automatically in about 10 seconds. Restart Grafana after
changing data source provisioning.

## Background and manual k6 load tests

`make obs-up` does not generate load. For short runs and the 72-hour test, see [k6 profiles and how to interpret the results](load-testing.md).

## Checks and experiments

`make obs-smoke` checks actual 200/404/405/502 responses, the cardinality limit
for unknown Host values, delivery of a fresh structured log entry, 9 scrape
targets, synthetic probes, data source health, the presence of 6 dashboards
and execution of all their queries. Log queries run **through the Grafana
plugin**. A query error fails the test; empty results for TLS and lazy counters
are acceptable. The script generates a small amount of test traffic, not a
load test. CI runs the same stack and checks.

Manual requests (substitute your APP_PORT if you changed it):

```sh
curl -i http://localhost:8080/probe.txt
curl -i http://localhost:8080/missing.txt
curl -i http://localhost:8080/upstream-error.txt
```

To test the response to a failure of **only the local fixture**:

```sh
docker compose -f deploy/monitoring/compose.yaml stop fixture
# DumbwaiterKnownObjectFailed fires after the scrape/evaluation delay + 1 minute.
# up{job="dumbwaiter"} stays at 1: the process is alive but the user request path is broken.
docker compose -f deploy/monitoring/compose.yaml start fixture
# The probe recovers and the alert resolves after the next scrape/evaluation.
```

Alerts cover a down scrape target, missing application or synthetic probe metrics,
a failed known-object probe, certificates expiring in less than 7 days and TLS
reload errors. Unit tests in `deploy/monitoring/alerts/tests.yaml` check pending
periods and recovery. The absence of TLS in local HTTP mode does not trigger an
alert. Monitor expected production TLS targets separately: `absent()` for an
arbitrary set of certificates is no substitute for an inventory. The stack has
no arbitrary latency/5xx thresholds, SLO burn-rate alerts or Alertmanager.
These require agreement on SLIs, objectives and notification routing.

## Security, storage and limitations

- All published ports bind to `127.0.0.1`. Admin/VM/VL/vmagent/vmalert have no
  authentication configured. Do not expose them to the internet.
- **The Docker socket gives Vector highly privileged access to the Docker daemon.
  A `:ro` mount does not block Docker API calls that change state.** Use this
  setup only on a trusted local machine. In production, use a separate log
  collector or a restricted Docker API proxy. The label filter limits log
  collection to the `dumbwaiter-monitoring` project and the `dumbwaiter` service,
  but it is not an access control boundary. Do not rename the Compose project
  with `-p` without updating the filter.
- Access logs include the path, Host, remote address and user-agent. The query
  string is not logged, but the path can also contain sensitive data. Set up
  redaction and access policies before routing real user traffic to the stack.
- Metrics and logs are retained for 7 days. Volumes survive `obs-down`. Time-based
  retention **does not limit disk usage**. Docker rotates logs (3 × 10 MB per
  container). The vmagent and Vector queues are limited to about 256 MiB each.
- Vector buffers logs on disk after reading them, but the Docker log source
  does not guarantee exactly-once delivery or replay. Stopping the collector
  can cause log loss. The application starts once Vector is ready to avoid
  losing startup logs.
- The stack has no cAdvisor or node exporter. RSS and CPU are process metrics,
  not percentages of container limits. Disk and node pressure require separate
  host monitoring.
- The default fixture does not simulate TLS/HTTP2/HTTP3, IAM, slow clients or
  saturation. The dashboards include the corresponding metrics, but this is not
  an end-to-end test of those scenarios. Use Go integration tests and load tests
  for those cases.

Stop the stack without deleting data:

```sh
make obs-down
```

Permanently delete **this stack's local metrics, logs, Grafana database and queues**
(irreversible; run only when you no longer need the history):

```sh
docker compose -f deploy/monitoring/compose.yaml --profile load --profile tools down --volumes
```

## If you see no data

1. Run `docker compose -f deploy/monitoring/compose.yaml ps` and `logs --tail=100`.
2. Open vmagent's `/targets`: distinguish DNS or connection errors from an empty series.
3. In Grafana, check that the Logs plugin loaded and the data sources are healthy.
   The first startup depends on the plugin catalog being available.
4. For logs, check Vector's health and the exact Compose labels. Do not set `-p`.
5. The scrape interval is 15s, the latency offset is 5s and the log batching
   interval is 1s. A single curl request may not appear immediately on a `rate()`
   graph. Wait a minute for several samples.
