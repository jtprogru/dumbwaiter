#!/usr/bin/env bash
set -euo pipefail

: "${IMAGE:?}" "${VERSION:?}"
tmp=$(mktemp -d)
proxy=
storage=
network=
cleanup() {
  set +e
  if [[ -n $proxy ]]; then
    docker logs "$proxy"
    docker rm -fv "$proxy" >/dev/null
  fi
  if [[ -n $storage ]]; then docker rm -fv "$storage" >/dev/null; fi
  if [[ -n $network ]]; then docker network rm "$network" >/dev/null; fi
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
trap 'echo "Image smoke test failed at line $LINENO" >&2' ERR

fail() { echo "$*" >&2; exit 1; }

# Inspect the image before mounting anything, independently of SSL_CERT_FILE.
user=$(docker image inspect -f '{{.Config.User}}' "$IMAGE")
[[ $user == 65532:65532 ]] || fail "Config.User='$user', want 65532:65532"
proxy=$(docker create "$IMAGE")
docker cp "$proxy:/dumbwaiter" "$tmp/dumbwaiter"
docker cp "$proxy:/etc/ssl/certs/ca-certificates.crt" "$tmp/roots.pem"
[[ -x $tmp/dumbwaiter && -s $tmp/roots.pem ]]
roots=$(openssl crl2pkcs7 -nocrl -certfile "$tmp/roots.pem" | openssl pkcs7 -print_certs | grep -c '^-----BEGIN CERTIFICATE-----')
echo "Image CA bundle: $roots certificates"
docker rm "$proxy" >/dev/null
proxy=

sandbox=(--read-only --cap-drop=ALL --security-opt=no-new-privileges)
export S3_ACCESS_KEY_ID S3_SECRET_ACCESS_KEY
S3_ACCESS_KEY_ID=$(openssl rand -hex 10)
S3_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
s3=(-e S3_ACCESS_KEY_ID -e S3_SECRET_ACCESS_KEY)
got=$(docker run --rm "${sandbox[@]}" "$IMAGE" -version)
[[ $got == "$VERSION" ]] || fail "-version printed '$got', want '$VERSION'"
docker run --rm "${sandbox[@]}" "${s3[@]}" \
  -v "$PWD/config.example.yaml:/etc/dumbwaiter/config.yaml:ro" "$IMAGE" -check

start() {
  local config=$1
  shift
  proxy=$(docker run -d "${sandbox[@]}" "${s3[@]}" "$@" \
    -p 127.0.0.1::8080 -p 127.0.0.1::9090 \
    -v "$config:/etc/dumbwaiter/config.yaml:ro" "$IMAGE")
  admin=http://$(docker port "$proxy" 9090/tcp)
  public=http://$(docker port "$proxy" 8080/tcp)
  for _ in {1..20}; do
    if curl -fs --max-time 1 "$admin/readyz" >/dev/null; then return; fi
    sleep 1
  done
  fail 'dumbwaiter readiness timeout'
}

stop() {
  local code
  docker stop "$proxy" >/dev/null
  code=$(docker inspect -f '{{.State.ExitCode}}' "$proxy")
  [[ $code == 0 ]] || fail "exit code $code after SIGTERM"
  docker rm "$proxy" >/dev/null
  proxy=
}

expect() { # status method host path
  local got
  got=$(curl -sS --max-time 10 -o /dev/null -w '%{http_code}' -X "$2" -H "Host: $3" "$public$4")
  [[ $got == "$1" ]] || fail "$2 $3$4: got $got, want $1"
}

start "$PWD/deploy/compose/config.yaml"
curl -fsS --max-time 5 "$admin/healthz"
curl -fsS --max-time 5 "$admin/metrics" | grep -F "dumbwaiter_build_info{version=\"$VERSION\""
expect 405 POST example.com /
expect 404 GET unknown.invalid /
stop

# Only RustFS gets the server key. The CA signing key stays on the runner.
mkdir "$tmp/tls"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
  -subj /CN=smoke-ca -addext basicConstraints=critical,CA:TRUE \
  -keyout "$tmp/ca.key" -out "$tmp/tls/ca.pem"
openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj /CN=storage.test \
  -keyout "$tmp/tls/rustfs_key.pem" -out "$tmp/server.csr"
openssl x509 -req -in "$tmp/server.csr" -CA "$tmp/tls/ca.pem" -CAkey "$tmp/ca.key" -days 1 \
  -extfile <(echo 'subjectAltName=DNS:storage.test,IP:127.0.0.1') -out "$tmp/tls/rustfs_cert.pem"
chmod 640 "$tmp/tls/rustfs_key.pem"
network=$(docker network create "dumbwaiter-${tmp##*/}")
export RUSTFS_ACCESS_KEY=$S3_ACCESS_KEY_ID RUSTFS_SECRET_KEY=$S3_SECRET_ACCESS_KEY
storage=$(docker run -d --network "$network" --network-alias storage.test \
  --group-add "$(id -g)" -v "$tmp/tls:/tls:ro" -e RUSTFS_TLS_PATH=/tls \
  -e RUSTFS_ACCESS_KEY -e RUSTFS_SECRET_KEY -e RUSTFS_CONSOLE_ENABLE=false "$(<scripts/rustfs-image.txt)")
docker exec -i -e SSL_CERT_FILE=/tls/ca.pem "$storage" sh -eu <<'SH'
url=https://127.0.0.1:9000
curl -fs --cacert /tls/ca.pem --retry-connrefused --retry 30 --retry-delay 1 --max-time 2 \
  "$url/health/ready" >/dev/null || { echo 'RustFS readiness timeout' >&2; exit 1; }
rc alias set local "$url" "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY" >/dev/null 2>&1
rc bucket create local/site
printf 'hello' | rc pipe local/site/probe.txt
SH

cat > "$tmp/config.yaml" <<'YAML'
server:
  admin: {addr: ":9090"}
  shutdown_delay: 1s
s3:
  endpoint: https://storage.test:9000
  region: us-east-1
  path_style: true
  access_key_id: ${S3_ACCESS_KEY_ID}
  secret_access_key: ${S3_SECRET_ACCESS_KEY}
sites:
  - hosts: [example.com]
    bucket: site
YAML

start "$tmp/config.yaml" --network "$network"
expect 502 GET example.com /probe.txt
docker logs "$proxy" 2>&1 | grep -Fo 'x509: certificate signed by unknown authority'
stop

start "$tmp/config.yaml" --network "$network" \
  -v "$tmp/tls/ca.pem:/etc/dumbwaiter/ca.pem:ro" -e SSL_CERT_FILE=/etc/dumbwaiter/ca.pem
probe=(-fsS --max-time 10 -H 'Host: example.com' "$public/probe.txt")
status=$(curl "${probe[@]}" -o "$tmp/body" -w '%{http_code}')
[[ $status == 200 ]] || fail "GET /probe.txt: got $status, want 200"
printf 'hello' | cmp - "$tmp/body"
curl "${probe[@]}" -I | tr -d '\r' > "$tmp/headers"
grep -E '^HTTP/[^ ]+ 200 ' "$tmp/headers"
grep -Fxi 'Content-Length: 5' "$tmp/headers"
grep -Fxi 'ETag: "5d41402abc4b2a76b9719d911017c592"' "$tmp/headers"
stop
