# Installing on a standalone server

English · [Русский](host.ru.md)

[Documentation](README.md)

Choose [Docker Compose](#docker-compose) to run in containers or [systemd](#systemd) to install the binary. If dumbwaiter terminates TLS itself, [prepare the certificates](#certificates-outside-kubernetes) before the first start.

## Docker Compose

`deploy/compose` provides two options for a single server.

`compose.yaml` puts Caddy in front of the proxy. Caddy automatically obtains Let's Encrypt certificates, redirects HTTP to HTTPS, and serves HTTP/2 and HTTP/3. It forwards requests to the proxy over plain HTTP on the internal Compose network. This is the simplest option: all you need is an A record pointing to the server.

```bash
cd deploy/compose
cp .env.example .env    # S3 credentials, domains for Caddy, image tag
$EDITOR config.yaml     # sites and buckets
docker compose up -d
docker compose logs -f dumbwaiter
```

List the domains twice: in `config.yaml` for routing and in `SITE_DOMAINS` in `.env` for certificates. Caddy forwards `Host` unchanged, so the proxy selects sites just as it would without Caddy. The `remote` field in the proxy's access log shows Caddy's address rather than the client's.

`compose.tls.yaml` runs without Caddy: the proxy listens directly on 80/TCP, 443/TCP, and 443/UDP. For incoming TLS connections, put the certificate in `deploy/compose/certs/<name>/tls.crt` and the key in `tls.key` in the same directory. The process running as UID/GID `65532:65532` must be able to read the configuration and both files. Group `65532` and mode `0640` are sufficient for the key. Mount the entire `certs` directory read-only so that when you replace the files using `rename`, the proxy picks up the new pair without restarting (within a minute by default). The certificates section below explains how to obtain them with certbot.

```bash
echo 'COMPOSE_FILE=compose.tls.yaml' >> .env
$EDITOR config.tls.yaml
docker compose up -d
```

The proxy reads its configuration only at startup. After editing it, run `docker compose restart dumbwaiter`. The admin port (9090) is published only on `127.0.0.1`. The Caddy setup also publishes the HTTP port (8080) there. On the host, vmagent or Prometheus can scrape `http://127.0.0.1:9090/metrics`. To check the service from the host, run `curl http://127.0.0.1:9090/readyz` and `curl -sI -H 'Host: example.com' http://127.0.0.1:8080/`. If the server already runs nginx, you can start just the proxy (`docker compose up -d dumbwaiter`) and point nginx at `127.0.0.1:8080`. The image contains neither a shell nor `curl`, so run probes from outside the container and view logs with `docker compose logs dumbwaiter`. A successful `/readyz` check does not verify S3 access: request a known object through the proxy.

### Trusted CAs for S3

For outbound HTTPS to S3, you can change the trusted CAs without rebuilding the image. Put trusted CA certificates only (no private keys) in `ca.pem` next to the Compose file. Make it readable by `65532:65532`. Choose one option for the `dumbwaiter` service:

- **Add a private CA:** add `./ca.pem:/etc/dumbwaiter/ca.pem:ro` to `volumes` and `SSL_CERT_FILE: /etc/dumbwaiter/ca.pem` to `environment`. Go also reads `/etc/ssl/certs`, so the built-in roots remain trusted in this image.
- **Replace the built-in bundle:** add `./ca.pem:/etc/ssl/certs/ca-certificates.crt:ro` to `volumes` instead, without `SSL_CERT_FILE`. Include every root you need in `ca.pem`, including any public roots.

After changing the mount or rotating the CA, run `docker compose up -d --force-recreate dumbwaiter` and fetch a known object through the proxy from each S3 endpoint. For Kubernetes, see [Helm and Kustomize](kubernetes.md#trusted-cas-for-s3).

## systemd

For a container-free installation, `deploy/systemd` includes a unit file, a configuration file, an environment file for credentials, and a system user definition. The service runs as the `dumbwaiter` user in a systemd sandbox with a read-only filesystem. It retains only `CAP_NET_BIND_SERVICE` so it can listen on ports 80 and 443 without root privileges. The default configuration assumes the proxy terminates TLS. If nginx or Caddy will run in front of it on the same host, remove `server.https` and `redirect_to_https` and set `server.http.addr` to `127.0.0.1:8080`.

The binary is statically linked, so you can build it anywhere:

```bash
GOOS=linux GOARCH=amd64 make build DIST_DIR=dist/linux-amd64
```

On the server, run these commands from the repository root. If you're using an unpacked [release](https://github.com/jtprogru/dumbwaiter/releases), replace `dist/linux-amd64/dumbwaiter` with `./dumbwaiter` in the first command.

```bash
sudo install -m 0755 dist/linux-amd64/dumbwaiter /usr/local/bin/dumbwaiter
sudo install -m 0644 deploy/systemd/sysusers.conf /etc/sysusers.d/dumbwaiter.conf
sudo systemd-sysusers
sudo install -d -m 0750 -g dumbwaiter /etc/dumbwaiter
sudo install -m 0640 -g dumbwaiter deploy/systemd/config.yaml /etc/dumbwaiter/config.yaml
sudo install -m 0600 deploy/systemd/dumbwaiter.env.example /etc/dumbwaiter/dumbwaiter.env
sudo install -m 0644 deploy/systemd/dumbwaiter.service /etc/systemd/system/dumbwaiter.service
sudo install -m 0644 deploy/host/sysctl.conf /etc/sysctl.d/90-dumbwaiter.conf
sudo sysctl --system

sudoedit /etc/dumbwaiter/dumbwaiter.env   # uncomment and set both S3 credentials
sudoedit /etc/dumbwaiter/config.yaml      # sites, buckets, certificate paths
```

The certificates must be in place before the first start or the proxy will fail to start. The next section explains how to obtain them. Once they're in place, run:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now dumbwaiter
journalctl -u dumbwaiter -f
```

systemd reads `EnvironmentFile` as root before dropping privileges, so the credentials file can remain `0600 root`. For the supplied configuration, uncomment and set both credentials. An unset or empty variable prevents startup.

## Certificates outside Kubernetes

The proxy does not implement ACME itself. Instead, certbot supplies the certificates. After each issuance, `deploy/host/certbot-deploy-hook.sh` copies `fullchain.pem` and `privkey.pem` to the location where the proxy reads them and sets their group. The copies are necessary because certbot restricts key access to root. The proxy rereads the files every `reload_interval`, so renewals do not require a restart.

```bash
sudo install -m 0755 deploy/host/certbot-deploy-hook.sh /etc/letsencrypt/renewal-hooks/deploy/dumbwaiter
sudo certbot certonly --standalone -d example.com -d www.example.com
```

By default, the hook writes to `/etc/dumbwaiter/tls/<name>/` with group `dumbwaiter`, as the systemd configuration expects. For Compose, edit the installed hook: set `TLS_DIR` to the absolute path to `deploy/compose/certs` and `TLS_GROUP` to `65532`. The directory name matches the certificate name in certbot, usually the first domain.

Initial issuance with `--standalone` works while the proxy is stopped and port 80 is free. At renewal time, the proxy already occupies port 80 and cannot serve challenge files from disk, so HTTP-01 will fail. The reliable option is DNS-01 with the certbot plugin for your DNS provider. This keeps the proxy out of the issuance process entirely, just like cert-manager in Kubernetes. A simpler option is to stop the proxy during renewal. This means a couple of seconds of downtime every two months. Certbot runs the pre- and post-hooks only when a certificate is due for renewal:

```bash
printf '#!/bin/sh\nsystemctl stop dumbwaiter\n' | sudo tee /etc/letsencrypt/renewal-hooks/pre/dumbwaiter
printf '#!/bin/sh\nsystemctl start dumbwaiter\n' | sudo tee /etc/letsencrypt/renewal-hooks/post/dumbwaiter
sudo chmod 0755 /etc/letsencrypt/renewal-hooks/pre/dumbwaiter /etc/letsencrypt/renewal-hooks/post/dumbwaiter
sudo certbot renew --dry-run
```

For Compose, replace `systemctl` in the hooks with `docker compose -f /path/to/compose.tls.yaml stop dumbwaiter` and the corresponding `start dumbwaiter` command. To skip this setup, use the Compose option with Caddy.

Both the proxy and Caddy use quic-go, which needs UDP buffers of about 7 MB and logs a warning at startup if they are too small. On the server, install `deploy/host/sysctl.conf` in `/etc/sysctl.d/` to fix this. You cannot raise these limits from inside the container.
