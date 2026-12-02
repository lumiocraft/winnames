# internal/mock

Local targets for demos and for classload's own tests. Nothing here talks to the network except on loopback.

`mock.Serve(ctx, addr, Options)` runs one server (an addr with no host binds to 127.0.0.1):

| Route | What it does |
| --- | --- |
| `/` | service info |
| `POST /register`, `POST /login`, `GET /grades`, `GET /me`, `POST /logout` | accounts and cookie or bearer sessions; `user1`..`user9999` / `password` and `admin` / `admin` exist already |
| `/echo` | echoes method, query, headers (Authorization, Cookie, x-api-key redacted) and body |
| `GET /slow?chunks=N` | chunked body, `Options.SlowBodyChunk` between chunks |
| `/status/{code}` | answers that status (200..599) |
| `/flaky?rate=&code=` and `/flaky/...` | the flaky mock at the top level (nth, drop, truncate, badjson) |
| `/ws` | WebSocket echo |
| `/m/<name>/...` | the feature mocks below |

`Options` (Latency, Jitter, ErrorRate, RateLimitRPS) shape the routes above, not `/ws`, `/m/` or `/__stats`.

Feature mocks (`mock.Start` gives each its own loopback port, `/m/<name>/` mounts them on the one server; every one has `/__stats` and `/healthz`, most have `POST /__reset`):

| Name | Routes |
| --- | --- |
| rest | `/items` list (limit, offset, tag, `x-total-count`), `/items/{id}` with ETag and 304, POST 201/409/422, PUT, DELETE |
| auth | `/login`, `/me`, `/cart`, `/cart/add` (state per session), `/admin` (403 for non-admins), session expiry |
| slow | `/slow?ms=`, `/slow/jitter`, `/slow/longtail?p50=&p99=` (log-normal), `/slow/stream`, `/slow/body?bytes=&bps=`, `/slow/hang` |
| flaky | `/flaky?rate=&code=`, `/flaky/nth?n=`, `/flaky/drop`, `/flaky/truncate`, `/flaky/badjson` |
| ws | `/ws` echo, `/ws/ticker?ms=`, `/ws/slowclose?ms=` (hand-written RFC 6455: masking, fragments, ping/pong, 1002 and 1009 closes) |
| limited | `/limited` token bucket per `x-api-key` or IP, `/limited/window` fixed window, 429 with Retry-After and X-RateLimit headers |

`SuiteOptions{Seed}` makes every random decision repeat. Delays are capped by `MaxDelay` (30 s).

## gRPC

`mock.ServeGRPC(ctx, addr)` (or `classload mock --grpc addr`, off by default) serves `echotest.v1.Echo` with server reflection, so `grpc` steps can run against the mock: `Unary` echoes its `text`, `ServerStream` sends three parts, `ClientStream` joins what it got, `Bidi` echoes per message, `Meta` echoes the `x-who` metadata, `Slow` takes 300 ms, `Fail` always answers NotFound. `mock.EchoServer(reflect)` hands the `*grpc.Server` to tests. The descriptor is built at runtime, no codegen.
