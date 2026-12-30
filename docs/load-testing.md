# Load testing with k6

English · [Русский](load-testing.ru.md)

[Documentation](README.md)

First, [start the local monitoring stack](monitoring.md#start-the-stack). For your first run, execute `make test-load-smoke` from the repository root: 30 seconds at 10 requests per second. Use `make obs-down` to stop the stack.

The tests run in the `grafana/k6:2.4.0` container. You don't need to install k6
on the host. Traffic goes **only to the local fixture** via `http://dumbwaiter:8080`
with Host `loadtest.local`. This is a separate alias for the same site/bucket.
It distinguishes load test traffic from blackbox probes (`dumbwaiter`) and manual
curl requests (`localhost`) in metrics and logs. The existing `scripts/loadtest.js`
for testing arbitrary objects remains unchanged.

## 72-hour background load

```sh
make obs-load-up    # Start or update the stack and the separate k6-background service
make obs-load-logs  # Show the run ID and k6 messages; Ctrl-C stops only the log viewer
make obs-load-down # Stop only the background load
```

A regular `make obs-up` **does not start** the load test. You must explicitly
enable the service through the `load` Compose profile. Each run lasts 72 hours
of active testing plus setup and up to 12 seconds for a graceful stop.
Six 10-minute stages repeat every hour:

| Stage | Target RPS |
|---|---|
| 1 | Ramp 10 → 50 |
| 2 | Ramp 50 → 200 |
| 3 | Hold at 200 |
| 4 | Ramp 200 → 80 |
| 5 | Ramp 80 → 10 |
| 6 | Hold at 10 |

The `ramping-arrival-rate` executor uses timeUnit=1s. Each iteration sends one
request, with redirects and retries disabled for measured traffic. k6 preallocates
100 virtual users (VUs) and allows up to 400. **The target RPS is not guaranteed**:
k6 reports dropped iterations if it runs out of VUs, and errors increase if the
server fails. Do not add `sleep()` inside an arrival-rate test iteration.

The container does not restart automatically on completion or failure. It retains
the exit code. Running `obs-load-up` again after a stop starts a new 72-hour run
with a new ID. It **does not resume** the previous run. Laptop sleep, Docker
shutdowns and resource shortages interrupt the test. For a true soak test, use
a host that never sleeps. `make obs-down` also stops both k6 services.

## Manual profiles with Make

Run `make obs-up` first, then:

```sh
make test-load-smoke   # 30s, 10 RPS, about 300 requests
make test-load-steady  # 5m, 100 RPS, about 30,000 requests
make test-load-spike   # 3m: low plateau → ramp up → 1m at 200 → ramp down → low plateau

# Equivalent command using the common entrypoint:
make test-load LOAD_PROFILE=spike
```

The command runs in the foreground, prints the k6 summary and exits with a
nonzero code if any threshold is breached. Ctrl-C interrupts the run. The
container is removed on exit, but results remain in VictoriaMetrics. Manual and
background loads **add up**. Run `make obs-load-down` first for an isolated
comparison.

For quick checks, you can shorten a manual profile's duration without changing
its RPS: `make test-load LOAD_PROFILE=spike LOAD_TIME_SCALE=0.1` (18 seconds).
You cannot shorten the background profile. Short tests produce fewer samples,
so take the time window into account when interpreting rates and quantiles on
the graphs.

## Request mix and pass criteria

Every 100 iterations include 85 GET requests for a known file, 10 HEAD requests,
4 expected 404 responses and 1 expected 502 via `/upstream-error.txt`. This
deterministic mix is for diagnostic graphs, **not a model of production users**.
The test checks entire GET response bodies. A truncated or incorrect body is a
failure even if the status is correct.

k6 accepts expected 404/502 responses through a per-request response callback,
so `http_req_failed` indicates an unexpected error or transport failure, not
every 5xx. About 1% of responses on the server graph should be 502s. Comparing
the two curves makes this difference visible rather than hiding it. Any 503
from admission control, timeout or incorrect body fails the check. Readiness
and setup requests are excluded from measured RPS and HTTP thresholds.

Thresholds: completed iterations >0, unfinished balance=0, dropped=0,
unexpected responses <0.1%, unexpected HTTP failures <0.1%. Manual profiles
also require p95<500ms and p99<1s. These are test budgets for the local fixture,
**not approved SLOs**. There is no `abortOnFail`: the background test keeps
generating traffic during experiments, and the final exit code indicates
whether the run breached correctness or delivery thresholds.

## What to look for in Grafana

[Load test / k6](http://localhost:3333/d/dumbwaiter-load) follows the approach
of `cubic-root · Load test`: plan/client/server comparisons, errors, request
phases and saturation.

- Use `profile` and `testid` to select a profile and an individual run. The
  entrypoint generates one ID per run and shares it across all VUs. Different
  processes do not write to the same series.
- Planned vs achieved RPS: the summed target rates and summed client completion
  rates for the selected runs alongside the total server RPS for Host
  `loadtest.local`. A separate panel shows each profile/testid's contribution.
- Client/server p99 and p95 for the blocked/connecting/sending/waiting/receiving
  phases. Client `http_req_duration` = send+wait+receive; it excludes connect
  and blocked time. **The difference between two p99s is not network latency**,
  so the dashboard does not subtract them.
- Errors: the rolling fraction of unexpected k6 HTTP results alongside server
  5xx responses, plus a separate cumulative fraction of incorrect status/body
  results since the start of the run.
- Dropped iterations, VUs, age of the latest sample, throughput and server
  CPU/RSS/in-flight requests/admission rejections. There is a link to Runtime / TLS.

Server metrics have no testid/profile labels, so selecting an individual k6 run
**does not filter them**. Server RPS and latency cover all load test runs on
this Host, while runtime metrics cover the entire process. Adding a unique
testid to application labels for correlation would cause unbounded cardinality
growth. For a clean comparison, run one test at a time or select all concurrent
runs and account for their combined RPS.

## Memory, delivery and disk space

k6 sends results directly to VictoriaMetrics at `/api/v1/write` every 5 seconds.
There is no need for a separate k6 scrape target. The tests use **native
histograms** (`K6_FEATURES=native-histograms`), which VictoriaMetrics stores in
`vmrange` buckets. The dashboard calculates rolling quantiles from buckets
rather than averaging precomputed p99s. The 72-hour profile disables Trend
thresholds and the end-of-test summary because they would require storing
millions of raw latency samples. Rate/counter thresholds remain enabled.
Short profiles retain the detailed summary.

The k6 version is pinned. Its `experimental-prometheus-rw` output is deprecated
in favor of OTLP but has been tested with this stack. Stale markers are disabled:
with native histograms, k6 2.4 mixes samples and histograms in the final batch,
which VM 1.156 rejects. After the run ends, series disappear according to the
usual staleness rules rather than immediately. Check the age of the last sample
and the container status. Remote write is no substitute for a reliable queue:
you may lose data if VM is unavailable. `obs-load-check` checks output errors
separately from the k6 exit code.

The 72-hour load pattern generates about **23.76 million requests** plus upstream
error logs. That means many gigabytes of raw access logs. The actual compressed
size depends on the data. Monitor Docker disk usage: 7-day retention does not
limit disk space consumption. Small fixture objects do not simulate large
downloads or slow clients.

Checks:

```sh
make obs-check       # Run JS contract tests and inspect all profiles; no load
make obs-load-check  # Run a real 30s smoke test and shortened steady/spike tests, ~80s
make obs-smoke       # Run all provisioned dashboard queries, including k6
```

`obs-load-check` verifies thresholds, the status mix, target RPS, metric delivery
and an actual quantile from a native histogram. CI runs the same checks but
**not** the 72-hour background test. A short test does not replace the full
72-hour run.
