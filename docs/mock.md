# The classload mock server: route contract

Local target for demos, examples and classload's own tests. It binds to loopback only and refuses any other address. Examples and tests may target only this mock.

Start it in code with `mock.Serve(ctx, addr, mock.Options{})`, over HTTPS with `mock.ServeTLS`, or per feature with `mock.Start`. The CLI command is `classload mock`.

All JSON answers have `content-type: application/json`. Errors are `{"error": "<message>"}` with the status code. Key order in the examples is not guaranteed. Numbers in examples are real output; tokens and timestamps change on every run.

## Options and CLI flags

| `mock.Options` field | CLI flag | Effect |
| --- | --- | --- |
| `Latency` | `--latency 50ms` | fixed delay before every shaped route |
| `Jitter` | `--jitter 20ms` | plus a uniform random delay from 0 to Jitter |
| `RateLimitRPS` | `--rate-limit 100` (not in the CLI yet) | token bucket over all shaped routes; above it, 429 with `retry-after: 1` |
| `ErrorRate` | `--error-rate 0.05` | this share of shaped requests answers 500 `{"error":"injected failure"}` |
| `SlowBodyChunk` | `--slow-chunk 50ms` (not in the CLI yet) | gap between chunks on `GET /slow` |
| `MaxUploadBytes` | `--max-upload 1048576` bytes (not in the CLI yet) | body cap on `POST /upload`, default 1 MiB |

Shaped routes: every route in the "Top-level routes" table. Not shaped: `/health`, `/healthz`, `/__stats`, `/ws*`, `/m/*`. The CLI exposes every option: `classload mock --listen addr --latency 50ms --jitter 20ms --error-rate 0.05 --rate-limit 100 --max-upload 1048576 --slow-chunk 50ms`, plus `--tls` with `--mtls require|optional`, `--http1-only` and `--mtls-write-dir DIR` for HTTPS, and `--grpc addr` for the gRPC echo service below.

## Top-level routes

### `GET /`
`{"service":"classload mock","routes":["/login", ...],"mocks":["rest","auth","slow","flaky","ws","limited"]}`

### `GET /health`
`200 {"status":"ok"}`. Never shaped, safe for readiness checks.

### `POST /register`
Request `{"user":"sam","password":"secret1"}`. User needs 3 to 40 characters, password at least 4.
- `201 {"user":"sam"}`
- `409 {"error":"user already exists"}` (also for `admin` and `user1`..`user9999`)
- `422` bad lengths, `400` body is not JSON

### `POST /login`
Request JSON `{"user":"sam","password":"secret1"}` or a form with the same two fields.
- `200 {"token":"c800e8f9519278fbf0aad492d40650e9","user":"sam","expires_in":300}` and `set-cookie: sid=<token>; HttpOnly; Path=/`
- `401 {"error":"wrong user or password"}`
Built-in accounts: `user1`..`user9999` with password `password`, and `admin` / `admin`. Registered users work too. A session lasts 300 s.
Later calls authenticate with the cookie `sid` or the header `authorization: Bearer <token>`.

### `GET /me` (needs a session)
`200 {"user":"sam","expires_at":"2026-12-02T13:29:15Z"}`.
`401 {"error":"login required"}` with no session, `401 {"error":"session expired or unknown"}` with a stale one; both carry `www-authenticate: Bearer realm="classload-mock"`.

### `POST /logout` (needs a session)
`204`, clears the cookie.

### `GET /grades?page=1&size=10` (needs a session)
40 rows per user (10 subjects x 4 terms), stable for a given user. `page` 1 or more, `size` 1..100, defaults 1 and 10; anything else is `422`.
```
{"user":"sam","page":1,"size":2,"total":40,"pages":20,
 "grades":[{"subject":"Math","term":1,"grade":87},{"subject":"Physics","term":1,"grade":80}]}
```
A page past the end gives `"grades":[]`.

### `GET /cart`, `POST /cart/add`, `DELETE /cart` (need a session; one cart per session)
- `POST /cart/add` request `{"sku":"A1","qty":2}` (`qty` defaults to 1) gives `200 {"sku":"A1","qty":2}` where qty is the new line total. No `sku` gives `422`.
- `GET /cart` gives `200 {"user":"sam","lines":{"A1":2},"count":2}`. A fresh login starts with an empty cart.
- `DELETE /cart` gives `204`.

### `GET /search?q=&page=1&size=10`
200 fixed products named like `red lamp 001`, each with one tag (new, sale, hot, eco, pro). Every word of `q` must appear in the name or tag, case-insensitive. Empty `q` matches all. Same paging rules as `/grades`.
```
{"q":"red lamp","page":1,"size":2,"total":4,"pages":2,
 "results":[{"id":1,"name":"red lamp 001","price":5,"tags":["new"]},{"id":51,"name":"red lamp 051","price":99.5,"tags":["new"]}]}
```

### `POST /upload` (multipart/form-data)
Plain fields and files in any number. Response `201`:
```
{"files":[{"field":"doc","filename":"doc.bin","size":3000,"sha256":"<hex>"}],"fields":{"title":"hello"},"bytes":3005,"limit":1048576}
```
`415` if the body is not multipart, `400` if it is malformed, `413 {"error":"body larger than the 1048576 byte limit"}` over the cap (the connection may also be reset for large bodies).

### `/echo` (any method)
Reflects the request. Authorization, Cookie and x-api-key header values are replaced by `[redacted]`. Body is read up to 1 MiB.
```
POST /echo?a=1  {"n":5}
{"method":"POST","path":"/echo","query":{"a":["1"]},"headers":{"content-type":"application/json",...},"bytes":7,"body":"{\"n\":5}","json":{"n":5}}
```
`json` is present only when the body parses as JSON; `body` is always the raw string.

### `GET /slow?chunks=10`
`text/plain`, one line `chunk N` per chunk with `SlowBodyChunk` (default 50 ms) between them, flushed each time. `chunks` 1..1000. Total time is about chunks x gap.

### `/status/{code}`
Answers that status, code 200..599. `{"status":418}`; 204 and 304 have no body. Anything else is `400`.

### `/flaky`, `/flaky/nth`, `/flaky/drop`, `/flaky/truncate`, `/flaky/badjson`
Same as the flaky mock below, at the top level.

### `/ws`
WebSocket echo (see the ws mock).

### `GET /__stats`
`{"mock":"mock","uptime_s":0.1,"requests":19,"in_flight":0,"by_status":{"200":14,"418":1},"by_path":{"GET /grades":1,"POST /login":2}}`. `by_path` keys are `"<METHOD> <path>"` and a request is counted when its handler returns, so a WebSocket is counted when it closes. Tests use this to compare the engine's counts with the server's.

## Feature mocks: `/m/<name>/...`

Each one is also available on its own loopback port with `mock.Start`. Each has `GET /__stats` (same shape as above), `GET /healthz` and most have `POST /__reset`. `SuiteOptions.Seed` makes every random decision repeat.

### `/m/rest/`
- `GET /items?limit=20&offset=0&tag=` gives a JSON array of `{"id":1,"name":"Item 001","price":53.21,"tags":["sale"],"stock":1}` and header `x-total-count`. `limit` 1..1000, `offset` 0 or more, else `422`. 100 items seeded.
- `GET /items/{id}` gives the item with an `etag`; `if-none-match` with that value gives `304`. `404` for an unknown id, `400` for a non-number.
- `POST /items` gives `201` with the item and a `location` header; `409` if the given id exists; `422` without a name or with a negative price; `400` for bad JSON.
- `PUT /items/{id}` gives `200`, `404`. `DELETE /items/{id}` gives `204`, `404`.

### `/m/auth/`
`POST /login`, `GET /me`, `GET /cart`, `POST /cart/add` as above (separate session store), plus `GET /admin` (`403 {"error":"admin only"}` unless logged in as admin). `SuiteOptions.SessionTTL` sets the expiry (default 5 min).

### `/m/slow/`
All answer `{"delay_ms":N}` unless noted. Delays are capped by `MaxDelay` (30 s).
- `GET /slow?ms=100` fixed delay.
- `GET /slow/jitter?ms=100&jitter=50` delay plus 0..jitter.
- `GET /slow/longtail?p50=10&p99=500` log-normal delay with that median and 99th percentile.
- `GET /slow/stream?chunks=N&ms=` chunked body.
- `GET /slow/body?bytes=N&bps=B` N bytes sent at B bytes per second.
- `GET /slow/hang` never answers until the client goes away or the cap is reached (`504 {"error":"hang ended"}`).

### `/m/flaky/`
`rate` is a probability from 0 to 1 and defaults to 0.2.
- `GET /flaky?rate=0.3&code=503` answers the given 4xx or 5xx (default 503; 503 and 429 add `retry-after: 1`) at that rate, else `200 {"ok":true}`.
- `GET /flaky/nth?n=5` every nth request fails with 500, counted over all clients; success is `{"ok":true,"n":<count>}`.
- `GET /flaky/drop?rate=` closes the connection with no answer.
- `GET /flaky/truncate?rate=` promises a JSON body and cuts it short.
- `GET /flaky/badjson?rate=` answers 200 with a body that does not parse, for example `{"ok":true,"items":[1,2,`.

### `/m/limited/`
- `GET /limited` token bucket per `x-api-key` (or client IP): `SuiteOptions.RateLimit` per second (default 50), `RateBurst` tokens (default 10). `200 {"ok":true,"key":"key:zz"}` or `429 {"error":"rate limit exceeded"}` with `retry-after`. Headers `x-ratelimit-limit`, `x-ratelimit-remaining`, `x-ratelimit-reset` on every answer.
- `GET /limited/window` fixed window of `WindowLimit` requests per `WindowLength` (defaults 20 per 1 s): `200 {"ok":true,"count":1}` or `429 {"error":"window limit exceeded"}`.

### `/m/ws/`
Hand-written RFC 6455 server: masking, fragments, ping/pong, close codes 1002 (protocol error) and 1009 (too big).
- `/ws` echoes every message with the same type.
- `/ws/ticker?ms=100` pushes `{"seq":n,"ts":...}` until the client leaves; send `stop` to end it.
- `/ws/slowclose?ms=500` answers the first message, then closes after the delay.

## HTTPS, HTTP/2 and mTLS: `mock.StartTLS`

`mock.StartTLS(addr, Options, TLSOptions, nil)` serves all of the above over TLS on loopback (any other address is refused). A CA, a server certificate for localhost / 127.0.0.1 / ::1 and a client certificate are generated in memory at start, valid for 24 hours, written nowhere. `TLSMaterial` gives the CA and client certificate PEMs and `ClientConfig(withClientCert)` for Go clients. HTTP/2 is offered by ALPN unless `TLSOptions.HTTP1Only`. `TLSOptions.ClientAuth` is `ClientAuthNone`, `ClientAuthOptional` or `ClientAuthRequired` (mTLS).

### `GET /tls/info`
```
{"proto":"HTTP/2.0","alpn":"h2","tls_version":"TLS 1.3","cipher":"TLS_AES_128_GCM_SHA256","connections_accepted":1,"client_cn":"classload-client"}
```
`client_cn` appears only when the client sent a certificate. `connections_accepted` counts TCP connections since start, so many requests over few connections shows HTTP/2 multiplexing.

## gRPC echo service

`classload mock --grpc addr` (off by default) also serves `echotest.v1.Echo` on that address with server reflection on, so `grpc` steps can run against the mock (`examples/grpc-echo.yaml` is built for it). The service has one method per shape: `Unary` echoes `text` as `echo:<text>`, `ServerStream` sends `part-0..2:<text>`, `ClientStream` answers `got:<texts joined by commas>`, `Bidi` answers each message with `bidi:<text>`, `Meta` echoes the `x-who` metadata value, `Slow` answers after 300 ms, `Fail` always returns NotFound. The proto descriptor is built at runtime; there is no codegen and no .proto file to install.

## Used by

`internal/e2e` runs the engine against these routes. See `internal/e2e/PLAN.md`.
