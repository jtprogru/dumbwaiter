"""Exercise the shipped ingress policies only in a fresh, single-node kind cluster."""

import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import uuid

NODE = "kindest/node:v1.35.0@sha256:452d707d4862f52530247495d180205e029056831160e22870e37e3f6c1ac31f"
CLIENT = "python:3.13.12-alpine3.23@sha256:bb1f2fdb1065c85468775c9d680dcd344f6442a2d1181ef7916b60a623f11d40"
CILIUM = "1.19.12"
APP = "app.kubernetes.io/name"
NS = "kubernetes.io/metadata.name"
ALLOWED = "200+metric"
BLOCKED = "3x-connect-timeout"
MATRIX = {
    "helm-default": set(),
    "helm-selectors": {"scraper"},
    "kustomize": {"scraper", "non-scraper"},
}
CLIENTS = {
    "scraper": ("monitoring", "vmagent"),
    "non-scraper": ("monitoring", "ordinary"),
    "wrong-namespace": ("other", "vmagent"),
    "unrelated": ("other", "ordinary"),
    **{f"local-{ns}": (ns, "ordinary") for ns in MATRIX},
}
PROBE = Path("scripts/cni_probe.py").read_text()


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*args, data=None, timeout=60):
    return subprocess.run(args, input=data, text=True, stdout=subprocess.PIPE,
                          check=True, timeout=timeout).stdout.strip()


def kubectl(*args, **kwargs):
    return run("kubectl", "--context", f"kind-{cluster}", *args, **kwargs)


def get(*args):
    return json.loads(kubectl("get", *args, "-o", "json"))


def apply(ns, manifest):
    kubectl("apply", "-n", ns, "-f", "-", data=manifest, timeout=120)


def setup_cilium():
    # The chart also creates resources in cilium-secrets; preserve its namespaces.
    kubectl("apply", "-f", "-", timeout=120, data=run(
        "helm", "template", "cilium", "cilium", "-n", "kube-system",
        "--repo", "https://helm.cilium.io", "--version", CILIUM, "--kube-version", "1.35.0",
        "--set", "ipam.mode=kubernetes,operator.replicas=1,policyEnforcementMode=default"))
    for resource in ("daemonset/cilium", "daemonset/cilium-envoy", "deployment/cilium-operator"):
        kubectl("-n", "kube-system", "rollout", "status", resource, "--timeout=300s", timeout=315)
    check_cilium()


def check_cilium():
    kubectl("wait", "node", "--all", "--for=condition=Ready", "--timeout=120s", timeout=135)
    require(len(get("nodes")["items"]) == 1, "expected a single-node kind cluster")
    require(get("cm/cilium-config", "-n", "kube-system")["data"]["enable-policy"] == "default",
            "Cilium enforcement is not enabled")
    kubectl("-n", "kube-system", "exec", "ds/cilium", "-c", "cilium-agent", "--", "cilium-dbg", "status")


def deploy(tmp, image):
    for ns in (*MATRIX, "monitoring", "other"):
        kubectl("create", "namespace", ns)
        require(get("namespace", ns)["metadata"]["labels"][NS] == ns, f"wrong namespace label: {ns}")

    repository, tag = image.split(":")
    config = {"s3": {"endpoint": "http://s3.invalid", "region": "local"},
              "sites": [{"hosts": ["site.invalid"], "bucket": "dummy"}]}
    for ns in MATRIX:
        if ns == "kustomize":
            (tmp / "config.yaml").write_text(json.dumps({**config, "server": {"admin": {"addr": ":9090"}}}))
            (tmp / "kustomization.yaml").write_text(json.dumps({
                "resources": [os.path.relpath("deploy/kubernetes/base", tmp)],
                "configMapGenerator": [{"name": "dumbwaiter-config", "behavior": "replace", "files": ["config.yaml"]}],
                "images": [{"name": "ghcr.io/jtprogru/dumbwaiter", "newName": repository, "newTag": tag}],
            }))
            manifest = kubectl("kustomize", str(tmp))
        else:
            values = {"config": config, "image": {"repository": repository, "tag": tag, "pullPolicy": "Never"}}
            if ns == "helm-selectors":
                values["networkPolicy"] = {"metricsFrom": [{
                    "namespaceSelector": {"matchLabels": {NS: "monitoring"}},
                    "podSelector": {"matchLabels": {APP: "vmagent"}},
                }]}
            manifest = run("helm", "template", "dumbwaiter", "deploy/helm/dumbwaiter", "-n", ns,
                           "--set", "config.s3.access_key_id=null,config.s3.secret_access_key=null",
                           "-f", "-", data=json.dumps(values))
        apply(ns, manifest)

    for name, (ns, label) in CLIENTS.items():
        apply(ns, json.dumps({
            "apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "labels": {APP: label}},
            "spec": {"automountServiceAccountToken": False, "restartPolicy": "Never", "containers": [{
                "name": "probe", "image": CLIENT, "command": ["sleep", "1800"],
                "securityContext": {"runAsUser": 65532, "allowPrivilegeEscalation": False},
            }]},
        }))
    for ns in MATRIX:
        kubectl("rollout", "status", "deployment/dumbwaiter", "-n", ns, "--timeout=120s", timeout=135)
    for ns in (*MATRIX, "monitoring", "other"):
        kubectl("wait", "-n", ns, "pod", "--all", "--for=condition=Ready", "--timeout=120s", timeout=135)


def policies():
    for resource in ("ciliumnetworkpolicies", "ciliumclusterwidenetworkpolicies"):
        require(not get(resource, "-A")["items"], f"unexpected {resource}")
    rules = get("networkpolicies", "-A")["items"]
    require(sorted(p["metadata"]["namespace"] for p in rules) == sorted(MATRIX),
            "expected just one NetworkPolicy per variant and no other ingress/egress policies")
    selectors = {}
    for rule in rules:
        ns, spec = rule["metadata"]["namespace"], rule["spec"]
        require(spec["policyTypes"] == ["Ingress"] and set(spec["podSelector"]) == {"matchLabels"},
                f"unexpected policy or egress restriction: {ns}")
        selectors[ns] = spec["podSelector"]["matchLabels"]
    return selectors


def snapshot(image, selectors):
    targets, clients = {}, {}
    period = 0
    for ns in (*MATRIX, "monitoring", "other"):
        for pod in get("pods", "-n", ns)["items"]:
            meta, spec, status = pod["metadata"], pod["spec"], pod["status"]
            name, labels = meta["name"], meta["labels"]
            container, = spec["containers"]
            state, = status["containerStatuses"]
            require(not spec.get("hostNetwork") and not meta.get("deletionTimestamp") and
                    state["ready"] and not state["restartCount"] and
                    any(c["type"] == "Ready" and c["status"] == "True" for c in status["conditions"]),
                    f"{ns}/{name}: host network, restart or not Ready")
            identity = meta["uid"], status["podIP"]
            if name in CLIENTS:
                require((ns, labels[APP]) == CLIENTS[name], f"wrong source: {ns}/{name}")
                clients[name] = identity
                continue
            require(labels[APP] == "dumbwaiter" and selectors[ns].items() <= labels.items() and
                    container["image"] == image, f"wrong target labels or image: {ns}/{name}")
            ports = {p["name"]: p["containerPort"] for p in container["ports"] if p["protocol"] == "TCP"}
            require(ports["admin"] != ports["http"], "port collision")
            for key, path in (("readinessProbe", "/readyz"), ("livenessProbe", "/healthz")):
                probe = container[key]
                require(probe["httpGet"]["path"] == path and probe["httpGet"]["port"] == "admin",
                        f"wrong {key}: {ns}/{name}")
                period = max(period, probe["periodSeconds"])
            targets[ns, name] = (*identity, ports["http"], ports["admin"])
        if ns in MATRIX:
            require(sum(key[0] == ns for key in targets) == 2, f"expected two replicas: {ns}")
            warnings = get("events", "-n", ns, "--field-selector=type=Warning")["items"]
            require(not warnings, f"{ns}: warning events: {[e['reason'] for e in warnings]}")
    require(clients.keys() == CLIENTS.keys(), "missing clients")
    return targets, clients, period


def check(ns, name, client, target, expected, control=False):
    _, ip, http, admin = target
    deadline = time.monotonic() + 30
    while True:
        public, actual = kubectl("exec", "-i", "-n", CLIENTS[client][0], client, "--",
                                 "python", "-", ip, str(http), str(admin), data=PROBE, timeout=20).split()
        require(100 <= int(public) <= 599, "missing public HTTP response")
        if not control or actual != BLOCKED or time.monotonic() >= deadline:
            break
    phase = "control" if control else "matrix"
    print(f"{phase} {ns} {client} {name} http={public} expected={ALLOWED if control else expected} actual={actual}")
    return actual == expected, actual


def exercise(image):
    selectors = policies()
    before = snapshot(image, selectors)
    targets, _, period = before
    start = time.monotonic()
    denied = []
    count = 0
    for (ns, name), target in targets.items():
        for client, (source, _) in CLIENTS.items():
            if source in MATRIX and source != ns:
                continue
            expected = ALLOWED if client in MATRIX[ns] else BLOCKED
            matches, _ = check(ns, name, client, target, expected)
            require(matches, f"unexpected admin access: {ns}/{name} from {client}")
            count += 1
            if expected == BLOCKED:
                denied.append((ns, name, client, target))
    require(count == 30 and len(denied) == 24, "incomplete matrix")
    time.sleep(max(0, start + 3 * period - time.monotonic()))
    require(policies() == selectors and snapshot(image, selectors) == before, "workloads or policies changed")
    print("Ready, /readyz, /healthz: stable for at least three probe periods; no restarts or warnings")

    # Change only destination ingress, then rerun the same negative assertion on every denied path.
    for ns in MATRIX:
        apply(ns, json.dumps({
            "apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
            "metadata": {"name": "sensitivity-control"},
            "spec": {"podSelector": {"matchLabels": selectors[ns]}, "policyTypes": ["Ingress"],
                     "ingress": [{"ports": [{"protocol": "TCP", "port": "admin"}]}]},
        }))
    for ns, name, client, target in denied:
        matches, actual = check(ns, name, client, target, BLOCKED, control=True)
        require(not matches and actual == ALLOWED, f"{ns}/{name}: extra allow not confirmed for {client}")
    require(snapshot(image, selectors) == before, "workloads changed during control")
    check_cilium()


def interrupt(signum, frame):
    raise SystemExit(128 + signum)


def main(tmp):
    os.environ.update(KUBECONFIG=str(tmp / "kubeconfig"), KUBECACHEDIR=str(tmp / "cache"),
                      HELM_CACHE_HOME=str(tmp / "helm-cache"), HELM_CONFIG_HOME=str(tmp / "helm-config"),
                      KIND_EXPERIMENTAL_PROVIDER="docker")
    for tool in ("git", "docker", "kind", "kubectl", "helm"):
        require(shutil.which(tool), f"missing required tool: {tool}")
    print(run("kind", "version"), run("helm", "version", "--short"), run("kubectl", "version", "--client"))
    print("Docker", run("docker", "version", "--format", "{{.Server.Version}}"), "Python", sys.version.split()[0])
    commit = run("git", "rev-parse", "HEAD")
    image = f"dumbwaiter:{cluster}"
    print(f"{cluster}: commit={commit} node={NODE} Cilium={CILIUM} client={CLIENT}")
    require(cluster not in run("kind", "get", "clusters").splitlines(), "cluster already exists")
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, interrupt)
    try:
        run("kind", "create", "cluster", "--name", cluster, "--image", NODE, "--config", "-", timeout=300,
            data="kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnetworking:\n  disableDefaultCNI: true\n")
        setup_cilium()
        run("git", "archive", "--output", str(tmp / "source.tar"), commit, "Dockerfile", "go.mod", "go.sum", "cmd", "internal")
        with (tmp / "source.tar").open("rb") as source:
            subprocess.run(["docker", "build", "--build-arg", f"VERSION={commit}", "-t", image, "-"],
                           stdin=source, check=True, timeout=420)
        run("kind", "load", "docker-image", "--name", cluster, image, timeout=120)
        deploy(tmp, image)
        exercise(image)
    finally:
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(sig, signal.SIG_IGN)
        try:
            run("kind", "delete", "cluster", "--name", cluster, timeout=120)
        finally:
            if run("docker", "images", "-q", image):
                run("docker", "image", "rm", image)


if __name__ == "__main__":
    cluster = "dw-" + uuid.uuid4().hex[:12]
    with tempfile.TemporaryDirectory(prefix=cluster) as folder:
        main(Path(folder).resolve())
    print("PASS: 30 paths, all 24 denials rejected after adding ingress; target CNI not tested")
