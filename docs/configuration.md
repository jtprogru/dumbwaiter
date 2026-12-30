# Configuration and request handling

English · [Русский](configuration.ru.md)

[Documentation](README.md) · [Routing](#proxy-behavior) · [S3](#connecting-to-s3) · [Headers](#response-headers) · [Limits](#limits-and-object-lookups)

## Minimal configuration

This example uses a private bucket. Set `S3_ACCESS_KEY_ID` and `S3_SECRET_ACCESS_KEY` in the process environment before starting the proxy. See [`config.example.yaml`](../config.example.yaml) for a complete list of settings with comments.

```yaml
s3:
  endpoint: https://storage.yandexcloud.net
  region: ru-central1
  access_key_id: ${S3_ACCESS_KEY_ID}
  secret_access_key: ${S3_SECRET_ACCESS_KEY}

sites:
  - hosts: [example.com, www.example.com]
    bucket: example-com
    not_found: 404.html
```

The proxy expands `${VAR}` using the environment, except in comments. An unset variable or an unknown field prevents startup. For `access_key_id` and `secret_access_key` in both `s3` and `sites[].s3`, the result of expansion must also be nonempty.

To check the configuration without starting the proxy:

```bash
dumbwaiter -check -config config.yaml
```

## Connecting to S3

- MinIO, Ceph, and most self-hosted storage systems require `path_style: true`. For AWS, leave it set to `false`.
- For anonymous access to a public bucket, omit `access_key_id` and `secret_access_key`. You can also set both to literal empty strings (`""`). With a complete key pair, the proxy signs requests using SigV4.
- A site can have its own `s3` block. It replaces the entire top-level block and inherits nothing from it.
- If the key lacks `s3:ListBucket` permission, S3 returns `403 AccessDenied` instead of `404` for a missing object. The proxy treats this as a 404, logs it at the `warn` level, and increments `dumbwaiter_s3_access_denied_masked_total`. This signal is ambiguous: it can mean either missing files or lost permissions. If the `403` response body contains a different error code, such as `SignatureDoesNotMatch`, the proxy returns `502` and logs the error code. `HEAD` responses have no body, so the proxy treats a `403` without an error code as a missing object.

## Timeouts and response streaming

- `server.read_header_timeout` limits only the time spent reading request headers over HTTP/1, HTTP/2, and HTTP/3. It does not apply to the request body or response transmission.
- `read_timeout` limits the time spent reading the entire request over HTTP/1 and HTTP/2. The proxy does not forward the request body to S3. If an HTTP/1 request declares a body, the proxy closes the connection after responding. This lets it write the response without waiting to read the rest of the request body. `write_idle_timeout` applies when writing headers, writing the body, and flushing the final buffers. The proxy clears the deadline after each operation so that waiting for the next chunk from S3 does not count against the downstream timeout. It sets the deadline again before the HTTP server's own final write. Public listeners have no absolute write timeout because it would cut off large downloads. On the S3 side, `timeout` limits the wait for response headers, and `read_timeout` limits the duration of a single blocking `Read` on the body. Time spent waiting for the downstream client between reads does not count toward that limit.
- If a transfer fails after the response has started, the proxy closes the HTTP/1 connection or resets the HTTP/2 or HTTP/3 stream. It cannot change a `200` already sent to the client. The outcomes metric and the `outcome` field in the access log record the interruption separately.

## Response headers

Once the proxy selects a site, it preserves any `Strict-Transport-Security`, `Content-Security-Policy`, `X-Frame-Options`, and `Referrer-Policy` headers configured in `sites[].headers`, even when it rejects a request because of a limit. The proxy does not add these four headers unless you configure them.

| Response | What the client receives |
|---|---|
| Object responses: `200`, `206`, `304`, `HEAD` | Site settings take precedence over allowed S3 metadata. `HEAD` and `304` responses have no body. |
| Directory redirect (`301`), plain-text `404`, `412`, `416` | The site's cache policy still applies. The proxy does not copy the object's content type, encoding, length, language, `Content-Disposition`, validators, or range headers into its own response. |
| Custom `404` page from S3 | The page retains its own metadata, including length and encoding. The proxy omits `ETag`, `Last-Modified`, `Accept-Ranges`, and `Content-Range` from both S3 and the site settings. |
| `502`, `503`, `504` | The proxy uses only the four security headers listed above from the site settings. These responses always include `Cache-Control: no-store`, and `503` also includes `Retry-After: 1`. |
| Unknown Host, unsupported method, HTTP → HTTPS redirect | Site settings do not apply. The HTTPS redirect is separate from the directory redirect. |

By default, the proxy sends `X-Content-Type-Options: nosniff`. Site settings can override it for objects, including custom `404` pages, and for directory redirects. For plain-text errors, the proxy always returns `nosniff`.

**When upgrading:** Previously, a `502` could inherit a long `max-age`. Check that your CDN's error caching rules do not override `no-store`. If clients need additional headers on `5xx` responses (for example, CORS headers), configure them on an external proxy.

## Migration: validating `sites[].headers`

Both `-check` and startup validate header names and values after expanding environment variables. Remove `Content-Length`, `Transfer-Encoding`, and `Connection`: the server chooses them for each response and HTTP version. For example, replace `headers: {Content-Length: "1024", Cache-Control: no-cache}` with `headers: {Cache-Control: no-cache}`. S3 can still supply the file size.

Use each header name only once per site, regardless of case (`Cache-Control` and `cache-control` conflict). Remove invalid characters from names and control characters, including CR and LF, from values. Run `dumbwaiter -check -config /etc/dumbwaiter/config.yaml` with the new binary in the service's environment. To roll back, use the previous image or binary with a validated configuration that has no conflicting headers.

## Migration: empty S3 environment variables

**Breaking change:** Previously, leaving both credential variables empty enabled anonymous access. Now both `-check` and startup fail if either credential field contains `${VAR}` and is empty after expansion. Before upgrading, run `dumbwaiter -check -config /etc/dumbwaiter/config.yaml` **with the new binary in the service's environment**. The check does not contact S3 or verify key permissions.

- For signed requests, set both variables in the Secret or environment file.
- For a public bucket, remove both variable references from the configuration. In Helm, set `access_key_id: null` and `secret_access_key: null` under `config.s3` in your values file to remove the chart's defaults. In Compose, also remove both variables from the service's `environment`.

To roll back, restore the previous binary or image with a validated, compatible configuration. For a private bucket, do not revert to empty credentials.

## Limits and object lookups

`server.max_in_flight` defaults to 256 and `sites[].max_in_flight` to 64. Each accepted request counts toward both limits through body transmission and buffer flushing. HTTP, HTTPS, and HTTP/3 share the limits. All domain aliases for a site share one site limit. When either limit is reached, the proxy immediately returns `503` with `Retry-After: 1` and `Cache-Control: no-store`, without queuing the request or contacting S3. Zero selects the default; negative values are invalid. These defaults limit concurrent work in the process. They do not reflect measured production capacity. Use a load test to tune them.

`sites[].lookup_timeout` (default `30s`) limits the time from the first S3 lookup until the proxy selects a response: the object, a directory index, the SPA index, or a custom 404 page. Fallbacks share the same time budget. When it expires, the proxy cancels the current S3 request and returns `504` with `Cache-Control: no-store`. The timer stops once the proxy selects a response, so transferring a large file can take longer. If the client cancels the request, the proxy cancels the upstream request even while streaming.

`sites[].directory_redirect: false` skips the extra `HEAD <path>/index.html` check when a URL without a trailing `/` does not match an object. The proxy still serves the index for `/` and `/docs/`. SPA and custom 404 handling remain unchanged. The check is enabled by default for compatibility. For example, if `/app.js` is missing and a custom 404 page is configured, disabling the check reduces the number of S3 requests from three to two. With directory redirects, SPA mode, and custom 404 pages disabled, a miss takes one S3 request.

```yaml
server:
  max_in_flight: 256
sites:
  - hosts: [example.com, www.example.com]
    bucket: example-com
    max_in_flight: 64
    lookup_timeout: 30s
    directory_redirect: false
    not_found: 404.html
```

Requests rejected at admission do not occupy slots. The `dumbwaiter_http_requests_in_flight` gauge also counts requests while the proxy handles those rejections, so it can exceed `max_in_flight`. Limit connections and rejected requests at the edge.

In-flight limits are no substitute for rate limiting or a CDN: even fast misses can generate many S3 operations. The proxy has no built-in cache yet and reads content from S3 on every request. Account for both S3 operation counts and traffic when planning capacity.

## Draining active transfers

After SIGTERM, `/readyz` returns `503` while `/healthz` remains available for `shutdown_delay`. The server then stops accepting new connections and waits up to `shutdown_timeout` for transfers to finish. When the process exits, any unfinished download is cut off, even if the client has already received `200`.

Helm and Kustomize default to a 5-second delay plus a 30-second timeout, with 40 seconds before forced termination. Both Compose examples and systemd use 1 second plus 30 seconds, with the same 40-second grace period. If you change the timeouts, leave some headroom in `terminationGracePeriodSeconds`, `stop_grace_period`, or `TimeoutStopSec`, respectively.

## Proxy behavior

- Routing by `Host`: multiple domains per site and multiple sites per instance, each site with its own bucket and prefix.
- Only `GET` and `HEAD` are supported. Other methods receive `405` with `Allow: GET, HEAD`.
- `/` and `/docs/` serve `index.html`, and `/docs` redirects to `/docs/`, as in nginx and S3 website hosting.
- Custom 404 pages (`not_found`) and SPA mode: `/users/42` gets the root `index.html`, but a missing `/app.js` still returns 404.
- The proxy forwards `Range`, `If-None-Match`, and `If-Modified-Since` to S3 unchanged, so `206` and `304` work without a proxy cache.
- The proxy preserves the object's `Content-Encoding`: precompressed `*.gz` files with the right metadata reach the client compressed.
- If an object was uploaded as `binary/octet-stream`, the proxy infers the content type from the file extension.
- Configured response headers such as HSTS or `Cache-Control` override object metadata.
- S3 access supports SigV4 signing with static keys or anonymous access to a public bucket, with path-style or virtual-hosted addressing.
- Optional TLS with SNI-based certificate selection, HTTP/2, and HTTP/3. The proxy reloads certificates from disk and picks up Secret updates from cert-manager without a restart.
- `/healthz`, `/readyz`, and Prometheus metrics on a separate admin port, with graceful shutdown on SIGTERM.
- Global and per-site limits on concurrent requests, a shared time budget for S3 object lookups, and a configurable directory index check.

## What's not supported or planned

The proxy has no cache: S3 and browser caching with `ETag` are sufficient for most workloads. For heavy traffic, put a CDN in front of the proxy. There is no tracing, but the proxy provides metrics and a JSON access log (`log.access: false` disables the log without affecting metrics). Wildcard domains are not supported.
