# End-to-end plan

Each test runs a real `spec.Test` through `engine.Run` against the local mock (docs/mock.md) and compares the engine's numbers with the mock's own `/__stats`. While `engine.Run` returns `ErrNotImplemented` every test skips. Run all: `go test ./internal/e2e/`. About 90 s with `-race`; `-short` skips the soak. `CLASSLOAD_E2E_LONG=1` makes the soak 10 minutes.

| Test | Proves | Pass condition |
| --- | --- | --- |
| TestAccountingMatchesServer | request counts and latency basics | engine count equals mock count (+-8), service p50 within 9..60 ms for a 10 ms endpoint, response >= service |
| TestRampClosed | staged closed model | peak VUs about 20, plateau second has at least 2x the first second's requests, run lasts 5..9 s |
| TestOpenModelConstantRate | open model honours the rate | 50/s for 4 s gives 200 +-10%, no drops |
| TestSpikeOpen | open staged spike | peak second at least 4x the base second, no failures |
| TestCoordinatedOmission | overload is not hidden | with 5 VUs for a 200 ms endpoint at 60/s: drops counted, or response p99 at least 2x service p99 |
| TestSoakIsFlat | no leak, no drift | halves within 15%, goroutines +30, heap +64 MiB at most |
| TestStressCrossesTheLimit | stress finds the limit | no failures at 40/s, 40%+ failing at 300/s against a 100/s limit, 429 counts match the mock |
| TestRateLimitAccounting | 429 handling | ok + limited = total, about 160 allowed, 429 are ErrStatus, counts match the mock |
| TestBreakpointAbortsEarly | abort_on_fail | state aborted, AbortedBy set, ends early, Passed() false |
| TestProfilesExpand (spike, soak, stress, breakpoint) | Profile expands to stages | traffic sent; soak flat, others vary |
| TestFlakyRate | failures and thresholds | 20..40% failures at a 30% mock, 503 count matches, strict threshold fails and loose passes |
| TestFlakyDropsHaveNoLatency | no-response failures | network errors counted, answered requests have latency |
| TestBadJSONFailsChecks | body checks | json_eq fails on invalid JSON |
| TestHTTP2UsesFewConnections | h2 multiplexes | h2 run at most 8 TCP connections for 40 VUs, HTTP/1.1 run at least 20; protocol asserted by a body check |
| TestMTLS | client certificate | with cert: all pass and the server sees the CN; without: every request a network error, no latency recorded |
| TestWebSocketEcho | ws transport | connect/send/expect/close, echo checks pass, round trip under 100 ms, connections match the mock |
| TestRefusedTestSendsNothing | duoforge.online is blocked | Run returns an error, mock sees 0 requests |
| TestContextCancelStopsPromptly | cancel | Run returns within 3 s with 10 requests hanging |
| TestCapsAreEnforcedBeforeTraffic | caps | skips until safety.Check caps VUs; then a refused test sends nothing |

## Notes for the engine and transport owners

- Runs against the real engine and `internal/httpx` on wip2. WebSocket uses a small stdlib client in `transport_test.go` (`buildTransports`) until `internal/wsx` exists; point it at wsx then.
- mTLS: `httpx.Options` has no client certificate or CA, so TestMTLS uses the stdlib client with a `*tls.Config`. For the CLI to run mTLS tests, httpx and `spec.Target` need a CA file, a client cert and a client key (file paths). The HTTP/2 test uses `InsecureSkipVerify` because the mock's CA is not in a trust store.
- Profiles are expanded by `scenario.ExpandPresets`; the test calls it first, as the CLI does.
- Assumed engine behaviour, all met on wip2: status >= 400 is `ErrStatus`, dropped arrivals are Samples with `ErrDropped`, `Result.AbortedBy` is set on abort, a refused Decision returns an error before any traffic.
- Result on wip2: all 19 tests pass.
