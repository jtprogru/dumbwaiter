#!/usr/bin/env bash
set -euo pipefail

image=rustfs/rustfs:1.1.0@sha256:2b7ab5b97481d4670de29826b09999ec809ad94e1825cec39642023477742620
tmp=$(mktemp -d)
cleanup() {
  if [[ -s $tmp/cid ]]; then
    docker rm -fv "$(<"$tmp/cid")" >/dev/null
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

RUSTFS_ACCESS_KEY=$(openssl rand -hex 10)
RUSTFS_SECRET_KEY=$(openssl rand -hex 20)
export RUSTFS_ACCESS_KEY RUSTFS_SECRET_KEY
docker run -d --rm --cidfile "$tmp/cid" -p 127.0.0.1::9000 \
  -e RUSTFS_ACCESS_KEY -e RUSTFS_SECRET_KEY -e RUSTFS_CONSOLE_ENABLE=false "$image" >/dev/null
unset RUSTFS_ACCESS_KEY RUSTFS_SECRET_KEY
cid=$(<"$tmp/cid")
addr=$(docker port "$cid" 9000/tcp)
[[ $addr =~ ^127\.0\.0\.1:[0-9]+$ ]]
export TEST_RUSTFS_PORT=${addr##*:}
for ((i=0; ; i++)); do
  if curl --noproxy '*' -fs --max-time 1 "http://$addr/health/ready" >/dev/null; then break; fi
  if ((i >= 30)); then echo 'RustFS readiness timeout' >&2; exit 1; fi
  sleep 1
done

TEST_A_ID=$(openssl rand -hex 10)
TEST_A_KEY=$(openssl rand -hex 20)
TEST_B_ID=$(openssl rand -hex 10)
TEST_B_KEY=$(openssl rand -hex 20)
export TEST_A_ID TEST_A_KEY TEST_B_ID TEST_B_KEY
# rc lives inside the disposable server. Never print its output or export root credentials to Go.
if ! docker exec -i -e TEST_A_ID -e TEST_A_KEY -e TEST_B_ID -e TEST_B_KEY "$cid" sh -eu >/dev/null 2>&1 <<'SH'
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY"
setup() {
  bucket=$1
  rc bucket create "local/$bucket"
  printf '%s' "$bucket" | rc pipe "local/$bucket/public/файл 1.txt"
  printf private | rc pipe "local/$bucket/private.txt"
  rc admin user add local "$2" "$3"
  printf '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::%s/public/*"]}]}' "$bucket" > /tmp/reader.json
  rc admin policy create local "$bucket" /tmp/reader.json
  rc admin policy attach local "$bucket" --user "$2"
}
setup site-a "$TEST_A_ID" "$TEST_A_KEY"
setup site-b "$TEST_B_ID" "$TEST_B_KEY"
SH
then
  echo 'RustFS fixture or IAM setup failed' >&2
  exit 1
fi

"${GO:-go}" test -tags integration -timeout=90s -count=1 -v -run '^TestRustFS$' ./internal/proxy | tee "$tmp/result"
grep -q '^--- PASS: TestRustFS ' "$tmp/result"
