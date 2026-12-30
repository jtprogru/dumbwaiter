# Verifying admin port isolation

English · [Русский](cni.ru.md)

[Documentation](README.md)

Run the checks from the repository root. [Configuring access in Helm](kubernetes.md#metrics-access) and [scraping metrics](metrics.md#scraping-in-kubernetes) are separate steps.

## Rendering manifests and testing in a disposable cluster

```sh
make check-network-policies  # render Helm and Kustomize manifests without a cluster
make test-integration-cni    # test real connections between Pods in kind
```

`make test-integration-cni` requires Git, Python 3, Docker with Linux containers, and access to container registries. CI uses kind `v0.31.0`, kubectl `v1.35.0`, and Helm `v4.3.1`. The script creates a single-node kind cluster with Kubernetes `v1.35.0` and Cilium `1.19.12` using a separate `KUBECONFIG`. It builds the application from **HEAD** (not from uncommitted sources) and applies the local templates in separate namespaces. On exit, it removes its cluster, temporary files, and application image tag. The quick checks and tag-based releases don’t run the separate `Pod isolation (kind + Cilium)` job.

## Access matrix

In kind, the test checks HTTP and `/metrics` via the Pod IP of each of the two replicas. In your target environment, check every replica. `200` means the response includes `dumbwaiter_build_info`. “No” means no TCP connection was established.

| Source | Helm defaults | Helm with [both selectors](kubernetes.md#metrics-access) | Kustomize base |
|---|---|---|---|
| `monitoring`, `app.kubernetes.io/name=vmagent` | No | 200 | 200 |
| `monitoring`, different label | No | No | 200 |
| Another namespace, vmagent label | No | No | No |
| Regular Pod in the application namespace | No | No | No |
| Regular Pod in an unrelated namespace | No | No | No |

Three connection timeouts are only a preliminary result. The test adds an ingress policy that allows access **only in the disposable kind cluster**. For every previously blocked path, the same denial check must then fail with `200` and the metric. This confirms that the listener works even when Helm blocks access by default and that the test detects unintended access. A result from kind doesn’t confirm that another CNI enforces the rules.

## Manually checking the target CNI

1. Get approval for the specific test cluster, namespace, and sources. Don’t use production. Verify that the current context matches the approved one, then specify it explicitly in all subsequent commands. Choose the release and Deployment. Check the Kubernetes version and the CNI agent images (confirm the version with the operator if necessary):

   ```bash
   kubectl config current-context
   ctx=approved-test; ns=web; release=dumbwaiter  # substitute the approved values
   k() { kubectl --context "$ctx" "$@"; }
   k version
   k get ds -A -o custom-columns='NS:.metadata.namespace,AGENT:.metadata.name,IMAGES:.spec.template.spec.containers[*].image'
   helm --kube-context "$ctx" list -n "$ns" --filter "^${release}$"  # for Helm
   k -n "$ns" get deploy,pod --show-labels
   k get ns --show-labels
   k -n monitoring get pod --show-labels
   k get networkpolicy -A -o yaml
   # For Cilium; for other CNIs, check the equivalent policies, including global rules.
   k get ciliumnetworkpolicies,ciliumclusterwidenetworkpolicies -A -o yaml
   ```

2. Compare the actual release, scraper, and namespace labels with the selectors in all active rules. Check for additional ingress permissions, source egress rules, service mesh settings, and policy enforcement by the agents. Choose the rows in the table that apply to the actual configuration. Don’t change policies or the labels of running Pods. Use approved, regular Pods without `hostNetwork`, including the scraper. If you need temporary clients, get approval for their namespace, image, and labels (the clients must not match any live Service). Give them unique names and record the names for cleanup. If there’s no approved source for a positive control, leave the check open.

3. On each replica, check the named ports, probe paths and intervals, Ready status, and restart counts. Repeat the commands below for each source–replica pair. If you have multiple nodes, cover both same-node and cross-node paths. Keep output containing addresses in your local terminal only.

   ```bash
   pod=replica-name; src=monitoring; client=client-name
   k -n "$ns" get pod "$pod" -o wide
   k -n "$src" get pod "$client" -o wide --show-labels
   k -n "$ns" describe pod "$pod"  # check Ports, Readiness, Liveness, Events
   ip=$(k -n "$ns" get pod "$pod" -o jsonpath='{.status.podIP}')
   port() { k -n "$ns" get pod "$pod" -o "jsonpath={.spec.containers[?(@.name=='dumbwaiter')].ports[?(@.name=='$1')].containerPort}"; }
   # For a client with Python 3; otherwise, make equivalent direct requests without a proxy.
   k -n "$src" exec -i "$client" -- python3 - "$ip" "$(port http)" "$(port admin)" < scripts/cni_probe.py
   ```

4. The first status code is the response from the public HTTP port for an unknown Host (`404` is acceptable). For the scraper, expect `200+metric`. When testing a denial, any established TCP session means access is possible, even if the response is `401/403/404`. For `3x-connect-timeout`, confirm that the CNI verdict shows a drop specifically at the destination’s ingress. Client, routing, proxy, or egress errors, a wrong port, a listener that isn’t ready, or the lack of a clear verdict do not count as a pass. Don’t add an allow rule as a control in a shared environment.
5. Wait at least three intervals of the less frequent probe, then recheck Ready status, `/readyz`, `/healthz`, events, and restarts. Delete only the clients you created, using the names you recorded (`k -n "$src" delete pod "$client"` **only for a temporary Pod**).
6. Record the date, person responsible, Kubernetes and CNI versions, deployment variant, replica count, results by role and replica (HTTP, admin, verdict), probe status, and cleanup. Don’t publish kubeconfig, addresses, secrets, the `/metrics` response body, or raw logs. If you suspect a vulnerability, follow [SECURITY.md](../SECURITY.md).

## Test results

- [2026-12-30 — Kubernetes 1.36.5 and Cilium 1.20.2, three nodes](reports/cni-2026-12-30.md)
