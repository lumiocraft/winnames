# Distributed runs

One coordinator, several workers, one merged result. Source: `internal/cluster`.

## Quick start (three machines or three terminals)

```sh
classload worker gen --dir ./cluster --host 10.0.0.11 --host 10.0.0.12   # token, cert.pem, key.pem
# on each worker (copy the three files over; keep key and token private):
classload worker --listen 0.0.0.0:7070 --cert cert.pem --key key.pem --token-file token --allow my-test-host.example
# on the coordinator:
classload run test.yaml --workers https://10.0.0.11:7070,https://10.0.0.12:7070 --token-file token --ca cert.pem -v
```

On one machine, loopback needs no TLS: `classload worker --listen 127.0.0.1:7071 --token-file token`, then `--workers http://127.0.0.1:7071,http://127.0.0.1:7072`.

Auto-join: the coordinator runs `classload run test.yaml --accept-workers :7000 --accept-cert c --accept-key k --min-workers 3 --token-file token`; each worker adds `--join https://coordinator:7000 --advertise https://thisworker:7070 --join-ca cert.pem`. Workers report every 5 seconds; one that is silent for 15 seconds, or busy, is not used. The coordinator starts when `--min-workers` have joined.

## How it works

1. The coordinator runs `safety.Check` on the whole test, splits it, and sends each worker its share. User counts are shared out exactly (10 users on 3 workers is 4+3+3), arrival rates are divided, iteration totals are divided, thresholds stay with the coordinator. Plans with fewer users or iterations than workers are refused.
2. It reads each worker's clock over 5 round trips and sends a common start time. All workers start, or none does.
3. Every second it polls each worker for a cumulative export (sparse HDR histograms, counters, per-second points) and merges them bucket by bucket. Percentiles come from merged histograms, never from averaged percentiles. Live ticks use the difference of two merged cumulative histograms.
4. Thresholds are judged on the merged data; `abort_on_fail` stops every worker.
5. A worker that stops answering for 10 seconds is marked lost. The run continues, the result is marked degraded, `classload run` exits 1, and the worker's last numbers stay in the totals.

Per-worker breakdown (checklist row 66): requests, failures, average rate, clock offset, skew (requests per unit of assigned load relative to the median worker; flagged outside 0.7 to 1.3), and live VUs, rate, p95 and error rate per worker through `Options.OnWorkers` for the dashboard.

## Safety

- The coordinator checks the test before contacting anyone. Every worker runs `safety.Check` again on its own share with its own flags. A worker ignores the allowlist inside the test and cannot be widened by the coordinator. `duoforge.online` stays blocked everywhere.
- A non-local target needs `safety.i_own_this`, `--yes <host:port>` (forwarded to workers) and `--allow` on the coordinator and on every worker.
- Caps (`--max-vus`, `--max-rate`, `--max-rps`, `--max-time`) are judged per worker on its share, by its own flags.
- Token: 16 or more characters, read from `--token-file`, `CLASSLOAD_CLUSTER_TOKEN` or `CLASSLOAD_TOKEN` (`classload serve --workers` takes only `--token-file` or `CLASSLOAD_CLUSTER_TOKEN`, because `CLASSLOAD_TOKEN` is the dashboard's own access token and the two must differ), never a flag, never printed or logged. Compared in constant time; failures are slowed down.
- A worker or registry refuses to listen beyond loopback without TLS unless `--insecure-network` is given. The coordinator refuses `http://` workers off loopback. `--ca` pins the workers' certificate. Joining workers must advertise `https://` or loopback.
- A worker refuses a share when a request or redirect would reach a host its rules refuse, and stops.
- Dead-man switch: a worker not polled for 15 seconds stops its own load.
- Data files (`feeders`) are read from the worker's `--data-dir`; absolute paths and `..` are refused. A `queue` feeder gives each worker every n-th row, so no row is used twice.
- One run per worker at a time.

## Measured (this repository's tests, local machine, race detector on)

- Three real worker processes, closed model against a local target: merged request count equals the target's hit count within the number of users; skew 0.99 to 1.00.
- Three workers against the built-in mock, open model at 90 iterations/s for 5 s plus a spike profile: 450 open arrivals (exactly 90 x 5), none dropped.
- `classload run --workers` with three workers on the mock: three shares of 1 user each, about 750 requests/s per worker (about 2250/s merged, under `-race`), skew 1.00.
- Worker killed mid-run, cancel, abort threshold, vanished coordinator, wrong token, cap refusal on one worker (nothing starts anywhere), TLS with a pinned certificate, join rules and expiry: all covered by tests.

No comparison with other tools has been measured here.

## Limits

- A worker marked lost keeps the numbers from its last successful poll, so its final second or so of requests is not in the totals (an undercount of about 1 s for that worker).
- A plan that uses `profile` must be expanded to stages before it reaches the cluster (`classload run` already does that when it loads the file).
- Clock offsets are measured once at start; a worker clock that drifts during a long run shifts its per-second points slightly. Totals and percentiles are unaffected.
- Worker auto-join trusts anyone holding the token: the token is the whole membership rule.
