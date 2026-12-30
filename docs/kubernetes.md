# Kubernetes: Helm and Kustomize

English · [Русский](kubernetes.ru.md)

[Documentation](README.md) · [Helm](#helm) · [Kustomize](#kustomize) · [S3 certificates](#trusted-cas-for-s3) · [Verifying admin port isolation](cni.md)

Both options support Gateway API, Ingress, and TLS termination in the proxy itself. The commands below assume the `web` namespace already exists. Run `kubectl config current-context` to check your context before applying the manifests.

## Where to terminate TLS

There are two options, depending on what sits in front of the proxy.

TLS at the Ingress or Gateway. The proxy listens for plain HTTP on `:8080`. The edge handles certificates and HTTP/3. This is the simplest option and the recommended one if your cluster already has Gateway API or an Ingress controller. The proxy receives HTTP/1.1 from the edge anyway, so enabling HTTP/3 on the proxy itself offers no benefit here.

TLS in the proxy. The `server.https` configuration block enables TLS on `:8443`, HTTP/2, and, with `http3: true`, HTTP/3 over UDP on the same port. A `LoadBalancer` Service exposes the proxy on port 443 over both TCP and UDP. Responses over TCP include an `Alt-Svc` header that tells the browser how to switch to HTTP/3.

## Helm

The chart is in `deploy/helm/dumbwaiter`. Choose a mode with a single flag: `httpRoute.enabled` for Gateway API, `ingress.enabled` for Ingress, or `tls.enabled` for TLS and HTTP/3 in the proxy itself. Supply the entire proxy configuration under `config` in the same format as `config.example.yaml`. The chart builds the listener addresses and the `server.https` block from `containerPorts` and `tls.*` to keep the ports in the configuration, Pod, and Service in sync. By default, the chart takes the hostnames for `HTTPRoute`, `Ingress`, and `Certificate` from `config.sites`.

```bash
kubectl -n web create secret generic dumbwaiter-s3 \
  --from-literal=S3_ACCESS_KEY_ID=... \
  --from-literal=S3_SECRET_ACCESS_KEY=...

helm upgrade --install dumbwaiter deploy/helm/dumbwaiter -n web -f my-values.yaml
```

`my-values.yaml` for TLS at the Gateway:

```yaml
config:
  s3:
    endpoint: https://storage.yandexcloud.net
    region: ru-central1
    access_key_id: ${S3_ACCESS_KEY_ID}
    secret_access_key: ${S3_SECRET_ACCESS_KEY}
  sites:
    - hosts: [example.com, www.example.com]
      bucket: example-com
      not_found: 404.html

s3:
  existingSecret: dumbwaiter-s3

httpRoute:
  enabled: true
  parentRefs:
    - name: public
      namespace: gateway-system
```

For TLS in the proxy, all you need is `tls.enabled: true` and a list of `tls.certificates`. The chart mounts the Secrets at `/etc/tls/<name>` and creates a `Certificate` for cert-manager and a public Service named `dumbwaiter-public` with 80/TCP, 443/TCP, and 443/UDP. Helm 4 uses server-side apply and preserves both entries for port 443. Helm 3 builds a client-side patch that merges ports by number and can drop one of the entries during an upgrade. To avoid that, set `tls.service.separateUDP: true` to put UDP in a separate Service. The same flag helps if your load balancer cannot mix TCP and UDP.

The chart refuses to render if you set `server.https` manually under `config` or enable `tls.redirectToHTTPS` with Ingress or Gateway. The latter creates a redirect loop: the edge sends plain HTTP to the proxy, gets a 301 redirect to HTTPS, and repeats the request. You can find example values for all modes in `deploy/helm/dumbwaiter/ci`. Run `make helm-lint` to check them.

### Metrics access

NetworkPolicy is enabled by default. An empty `networkPolicy.metricsFrom` blocks access to the admin port from other Pods. Configure the allowlist before enabling scraping:

```yaml
networkPolicy:
  metricsFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
      podSelector:
        matchLabels:
          app.kubernetes.io/name: vmagent
```

Selectors in the same list item use **AND** logic: only Pods labeled `app.kubernetes.io/name=vmagent` in the `monitoring` namespace get access. Substitute your scraper’s actual labels. The public ports are open to everyone. UDP is allowed only when both TLS and HTTP/3 are enabled.

NetworkPolicy rules are additive. Check that no other policy grants access to everyone. `make check-network-policies` checks the Deployment labels, the combined ingress rules, and the `targetPort` of public Services in the manifests rendered by Helm or Kustomize. To confirm that the CNI enforces the rules, [test connections between Pods](cni.md). Then [set up metrics scraping](metrics.md#scraping-in-kubernetes).

## Kustomize

Unlike the Helm chart, the base NetworkPolicy grants access to the admin port to **all Pods in the `monitoring` namespace**. Make sure this matches your access model.

The manifests in `deploy/kubernetes` consist of a Kustomize base and three overlays:

- `overlays/gateway` adds an `HTTPRoute` for Gateway API;
- `overlays/ingress` adds a traditional `Ingress` with cert-manager;
- `overlays/tls` enables TLS and HTTP/3 in the proxy: a `LoadBalancer` on 80/TCP, 443/TCP, and 443/UDP, plus a `Certificate` for cert-manager.

Before applying the manifests, update the domains, bucket, and endpoint in the chosen overlay’s `config.yaml`. Also update the name of the Gateway, IngressClass, or ClusterIssuer as appropriate.

Store the S3 credentials in a Secret. The Deployment loads them via `envFrom`:

```bash
kubectl -n web create secret generic dumbwaiter-s3 \
  --from-literal=S3_ACCESS_KEY_ID=... \
  --from-literal=S3_SECRET_ACCESS_KEY=...
```

For TLS at the edge:

```bash
kubectl -n web apply -k deploy/kubernetes/overlays/gateway
```

For TLS in the proxy, you must use server-side apply:

```bash
kubectl -n web apply --server-side -k deploy/kubernetes/overlays/tls
```

Client-side apply merges Service ports by number and drops one of the two entries for port 443 (TCP or UDP). Server-side apply distinguishes them by the combination of `port` and `protocol`.

Instead of running `kubectl` directly, you can preview the changes with `make diff OVERLAY=tls NAMESPACE=web` and then apply them with `make deploy OVERLAY=tls NAMESPACE=web`.

The configuration is mounted from a ConfigMap with a hash in its name, so Kubernetes replaces the Pod when the configuration changes. The proxy reads its configuration only at startup.

## Trusted CAs for S3

If a private CA issued your S3 endpoint’s certificate, mount its CA certificates at startup. No image rebuild is needed. This affects outbound HTTPS to **all** S3 endpoints, not the certificates served to clients. Put only trusted CA certificates in `ca.pem` (PEM format, no private keys). Create or update the ConfigMap in the same namespace as dumbwaiter:

```bash
kubectl -n web create configmap dumbwaiter-ca --from-file=ca.pem \
  --dry-run=client -o yaml | kubectl apply -f -
```

**Helm:** add these entries to `my-values.yaml` and run the Helm upgrade command above:

```yaml
extraEnv:
  - name: SSL_CERT_FILE
    value: /etc/custom-ca/ca.pem
extraVolumes:
  - name: custom-ca
    configMap:
      name: dumbwaiter-ca
extraVolumeMounts:
  - name: custom-ca
    mountPath: /etc/custom-ca
    readOnly: true
```

**Kustomize:** add this patch to the `patches` list in your overlay’s `kustomization.yaml`. Keep any existing patches, then reapply the overlay:

```yaml
patches:
  - patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: dumbwaiter
      spec:
        template:
          spec:
            containers:
              - name: dumbwaiter
                env:
                  - name: SSL_CERT_FILE
                    value: /etc/custom-ca/ca.pem
                volumeMounts:
                  - name: custom-ca
                    mountPath: /etc/custom-ca
                    readOnly: true
            volumes:
              - name: custom-ca
                configMap:
                  name: dumbwaiter-ca
```

**To replace the built-in bundle** instead of adding a CA, put every root you need in `ca.pem`, including any public roots. Omit `SSL_CERT_FILE` and change the `custom-ca` mount in either example to `mountPath: /etc/ssl/certs/ca-certificates.crt` with `subPath: ca.pem`. Setting `SSL_CERT_FILE` alone does not restrict trust to that file: Go also reads `/etc/ssl/certs` in this image.

Updating this external ConfigMap alone does not restart Pods. After rotating the CA, run `kubectl -n web rollout restart deployment/dumbwaiter` and wait for `kubectl -n web rollout status deployment/dumbwaiter` (adjust the Deployment name if needed). Fetch a known object through the proxy from each S3 endpoint. `/readyz` does not contact S3.

## TLS and HTTP/3 limitations

- Kubernetes has supported mixing TCP and UDP on a single `LoadBalancer` since 1.26, but your cloud load balancer must support it too. Otherwise, you need two Services with a shared static IP address. In the chart, use `tls.service.separateUDP` and pin the IP address with provider-specific annotations in `tls.service.annotations`.
- You need cert-manager with DNS-01. HTTP-01 won’t work: traffic on port 80 of the load balancer goes to the proxy, not to the cert-manager solver.
- At startup, quic-go may warn that it couldn’t increase the UDP receive buffer. You can’t fix this from inside an unprivileged container. Setting `sysctl net.core.rmem_max=7500000` and `net.core.wmem_max=7500000` on the nodes helps, but HTTP/3 works without these changes.
- If the client’s IP address changes (for example, when switching from Wi-Fi to LTE), the QUIC connection may land on a different Pod and drop. The browser will reconnect, but connection migration between Pods doesn’t work.
- With `http3: true`, dumbwaiter now applies `server.read_header_timeout` to each HTTP/3 stream. The timeout is 10 seconds if the key is absent. Otherwise, the configured value applies. If the full headers don’t arrive in time, the server resets only that stream. Caddy and Ingress timeouts are unchanged.
- `h3_max_incoming_streams` limits the number of concurrent streams per connection. Measure resource usage from many connections and incomplete requests separately. Don’t count QUIC PING as activity that extends the HTTP/3 application idle timeout.
