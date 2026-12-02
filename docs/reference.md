# Reference

Verified against the current build with `classload <cmd> -h`.

## Commands in this build

| Command | What it does |
| --- | --- |
| `run <test.yaml> [flags]` | Run a test. |
| `plan <test.yaml>` | Validate, apply the safety check, print the plan. Sends nothing. |
| `mock [flags]` | Local target on loopback. |
| `gate --summary run.json [flags]` | Turn a summary into an exit code. |
| `runs save\|list\|show\|pin\|compare` | Local run history (`--dir D`, or `$CLASSLOAD_HOME/runs`). |
| `version` | Print the version. |

| `check <url> [flags]` | Security and resilience checks for a target you own. See [check.md](check.md). Exit 6 on findings. |
| `serve [--listen addr]` | Live dashboard (`--token` or `CLASSLOAD_TOKEN` is required when `--listen` is not loopback; also `--workers`, `--ca`, `--token-file`, `--otel-endpoint`, `--prom-remote-write`, `--pprof` and the safety flags. Start it in a directory you are fine exposing to request bodies: `include` and `body_file` in pasted YAML resolve against its cwd), default `127.0.0.1:7979`. Endpoints `/api/state`, `/api/run` (needs `Content-Type: application/json`), `/api/stop`, `/api/result`, `/events`. |
| `import <har\|curl\|openapi\|postman> <file\|->` | Write a test file. Flags `--base-url`, `--out`, `--force`, `--correlate`, `--env`, `--include-static`. See [importers](importers.md). |
| `record --target <origin> --out f.har` | Record traffic through a loopback proxy. |
| `compare <ref-A> <ref-B>` | Same as `runs compare`. |
| `worker --listen addr [--cert c --key k]`, `worker gen --dir d` | Cluster worker and its token and certificate. Used by `run --workers`. See [CLUSTER.md](CLUSTER.md). |

### Status of this build

Run for real for these docs (wip13, loopback mock): closed and open workloads, `weights`, `pacing`, think times, feeders, extract and checks, setup/teardown, groups, `include`, custom metrics, multipart upload, WebSocket steps, `auth:` (bearer and basic), `run`, `plan`, `gate`, `runs`, `import curl` and `import har`, `record`, `serve` with `/api/run`, `check`, `worker` with `run --workers` (two loopback workers), the safety refusal (exit 4). Every `examples/*.yaml` that targets the mock ran and passed. gRPC and GraphQL were run for real on wip18: `examples/grpc-echo.yaml` against `classload mock --grpc localhost:50051`, `examples/graphql-echo.yaml` against the plain mock, the `grpc status <Name>(<code>)=<count>` breakdown on a failing step, and the `operation_name` validation error on a two-operation document.

Not run for these docs: `check --ai` (needs your own free-tier key), OpenAPI and Postman import, `breakpoint` (2 minute example), `examples/ci/*`, telemetry push (`--otel-endpoint`, `--prom-remote-write`), TLS between workers, auto-join (`--accept-workers`), `api_key` and `oauth2_client_credentials` auth.

Not in the CLI: `init`, and HTML/CSV/JUnit reports written by `run` itself (`gate --junit` writes JUnit XML; the run summary is `--summary-json`). `docs/parity.md` is the ledger, but check its date: rows can lag the code, so a `not started` there is not proof a feature is missing.

Things classload will not do: managed multi-region cloud zones, SAP/Citrix/RDP/Oracle, real-browser load at scale, 5M+ VU managed infrastructure, 24/7 vendor support.

## check flags

`classload check <url>`: `--level` (L0, L1 default, L2 with `--resilience` and `--resilience-confirm <host>`, tuned by `--res-conns` and `--res-hold`), `--dry-run` (list every request and the budget, send nothing), `--fail-on info|low|medium|high|critical` (exit 6 at or above, default `high`), `--only`, `--skip`, `--format`, `--out`, `--max-requests`, `--path`, `--api-path`, `--login-url --login-field --test-user` (lock-out style checks), `--redirect-url` (with `--redirect-key`, default `next`), `--http-url` (plain-http address for the TLS redirect check), `--ca-file`, `--smart`. Non-local targets need `--i-own-this`, `--yes host:port`, `--allow host`. `--ai` lets a free AI provider order the checks and explain findings (`--ai-model provider=name` picks the model, repeatable; or `CLASSLOAD_AI_MODEL_<PROVIDER>`): you bring your own key in `GEMINI_API_KEY`, `GROQ_API_KEY` or `OPENROUTER_API_KEY` (use a free tier; OpenRouter models must be `:free`), `--ai-show` prints the exact prompts first, and coverage never changes. `--agent` runs a bounded verification loop after the checks: probes from a fixed menu (chosen by rules, or by the model with `--ai`) confirm or contradict findings, at most `--ai-agent-steps` rounds (1-5, default 3) and 32 probes, within the same budget, host gate and level as the rest of the run. Not run for these docs.

## run flags

| Flag | Meaning |
| --- | --- |
| `--summary-json FILE` | Write the run summary for `gate`. |
| `-v` | Print plan, safety decision and per-step results. |
| `--quiet` | Print only the final result. |
| `--seed N` | Random seed (0 is time-based). |
| `--yes host:port` | Confirm a non-local target. |
| `--allow host` | Host the run may reach. Repeatable. Required for non-local targets. |
| `--allowlist-file F` | One allowed host per line. |
| `--deny host` | Never reach this host. Repeatable. Also `CLASSLOAD_DENY`, comma separated. |
| `--workers a,b` `--token-file F` `--ca F` | Run on workers (recipe 10). `--accept-workers addr`, `--accept-cert`, `--accept-key`, `--min-workers N`, `--join-wait D` let workers join instead. |
| `--otel-endpoint URL` `--prom-remote-write URL` | Push run metrics every interval (also `CLASSLOAD_OTEL_ENDPOINT`, `CLASSLOAD_PROM_REMOTE_WRITE`). Not run for these docs. |
| `--pprof addr` | Serve pprof on a loopback address, off by default. |
| `--insecure-network` | Allow cluster traffic without TLS beyond loopback. Closed lab networks only. |
| `--max-vus N` `--max-rate N` `--max-rps N` `--max-time D` | Lift a cap. Defaults 1000, 1000/s, 2000/s, 1h. |

## mock flags

`--listen addr` (default `127.0.0.1:8787`, loopback only), `--grpc addr` (also serve the gRPC echo service `echotest.v1.Echo` with server reflection on this address, off by default; `examples/grpc-echo.yaml` runs against it), `--latency D`, `--jitter D`, `--error-rate F`, `--rate-limit RPS`, `--max-upload BYTES`, `--slow-chunk D` (gap between body chunks on `/slow`), `--tls` with `--mtls require|optional`, `--http1-only` and `--mtls-write-dir DIR` (writes the throw-away `ca.pem`, `client.pem` and `client.key`, mode 0600, so a test can use `target.tls` `ca_file`, `cert_file` and `key_file`; local test keys only). Routes include `/`, `/login`, `/register`, `/grades`, `/echo`, `/slow`, `/status/{code}`, `/ws`. Login body is `{"user":"user1","password":"password"}`; users `user1`..`user9999`.

## gate flags

`--summary F` (required), `--threshold metric:expr` (repeatable), `--baseline F`, `--regression metric:stat:+10%` (repeatable, needs baseline), `--junit F`, `--prometheus F`, `--github`, `--json`, `--webhook URL`.

Statistics: `avg min max med count rate p(90) p(95) p(99) p(99.9)`. Operators `< <= > >= == !=`. Note: in `gate`, write `p(95)`, in test-file thresholds write `agg: p95`. A metric missing from the run fails its rule. `+10%` lets a value rise 10%; `-5%` lets it drop 5%.

Exit codes for `gate`: 0 pass, 1 rule or regression failed, or the run was interrupted, 2 bad usage. A summary with `interrupted: true` always fails the gate.

## Test file

```yaml
name: demo
target: {base_url: http://localhost:8787}   # http2, keep_alive, insecure_skip_verify, request_timeout, max_conns_per_host
safety: {i_own_this: false, host: "", allowlist: []}   # required for non-local targets
vars: {key: value}                          # use as {{key}}
setup: [...]                                # steps that run once before the workload
teardown: [...]                             # steps that run once after it
metrics: [{name: my_metric, kind: counter}] # custom metrics fed by record
warmup: 5s                                  # discard samples that start in this window
scenarios:
  - name: n
    workload: ...
    think: {kind: uniform, min: 100ms, max: 400ms}
    env: {key: value}                       # vars only this scenario sees
    pacing: 1s                              # closed model: fixed iteration length
    graceful_stop: 5s                       # time to let iterations finish at the end
    steps: [...]
thresholds:
  - {metric: http_req_duration, agg: p95, op: "<", value: 300}   # milliseconds
```

### auth

`auth: {kind, token, user, password, header, token_url, client_id, client_secret, scope}` adds credentials to every request. `kind`: bearer, basic, api_key, oauth2_client_credentials. Values use `${VAR}` from the environment. A secret is never printed (`bearer (secrets hidden)`) and never written to the summary. See cookbook recipe 9.

### workload

`model: closed` uses `vus` and `duration`. `model: open` uses `rate` per `time_unit` (default 1s), `prealloc_vus`, `vu_pool`. Also `stages: [{duration, target}]`, `profile` (spike, soak, stress, breakpoint), `iterations`, `per_vu`, `start_after`. `vu_pool` is bounded by `--max-vus`.

### think

`kind`: none, fixed (uses `mean`), uniform (`min`,`max`), normal (`mean`,`stddev`), exponential.

### step

`name`; one protocol block: `http: {method, path, headers, body, form, multipart, body_file}`, `protocol: ws` with `ws: {action: connect|send|expect|close, path, message, timeout}`, `protocol: graphql` with `graphql: {path, query, variables, operation_name, headers}`, or `protocol: grpc` with `grpc: {rpc, message, metadata, stream, messages, max_recv}`; `extract`; `checks`; `think`; `group`; `record`; `include`.

`graphql` posts the operation to `path` (default `/graphql`) as `{"query", "variables", "operationName"}`. A variable value that parses as JSON (a number, `true`, an object) is sent as that JSON value, anything else as a string. A 200 answer whose body has a non-empty `errors` array counts as a status failure with the first error message. When the document holds more than one operation, `operation_name` is required and must name one of them.

`grpc` calls `rpc` (fully qualified `package.Service/Method`) with no generated code: method descriptors come from server reflection (v1, with v1alpha fallback), so the server must enable reflection. `message` and `messages` are JSON documents mapped onto the request type, `metadata` sets call metadata, and the reply is kept as JSON (an array of messages for server and bidi streams) so `body_json` extracts and checks work. `stream: server|client|bidi` selects the streaming shape; `max_recv` bounds how many replies a receiving stream reads (default 100, so an endless stream cannot hang a VU). The step status is the gRPC code number (0 is OK). A non-OK code is classed like its HTTP shape: a deadline is a timeout, Unavailable (server down) is a dial failure, a local cancel is network, and every code the server actively answered with (NotFound, Unimplemented, PermissionDenied, ...) is a status failure; the message keeps the gRPC code name, and the console error summary breaks failed gRPC calls down by code as `grpc status <Name>(<code>)=<count>` (gRPC codes run 0-16, below every HTTP status, so the two never mix). The base URL scheme selects TLS (`https`) or plaintext (`http`); the same AllowHost and dial-control safety rules as HTTP apply to the connection. gRPC TLS honors `insecure_skip_verify` only: it does not use `target.tls` client certificates or the `resolve:` map, which the HTTP transport does.

### bodies

One of `body`, `form`, `multipart` or `body_file` per step; GET and HEAD take none of them. `form: {field: value}` is sent as application/x-www-form-urlencoded, sorted by field. `multipart: [{name, value} | {name, file, content_type}]` is sent as multipart/form-data with a random boundary; each part needs a name and exactly one of `value` or `file`. `body_file: path` sends a file's contents. File paths are relative to the test file and must stay inside its directory; one file may be up to 16 MiB. A text body_file is interpolated like any other string, a binary one is sent as is. All files are read once before the run, so a missing or unreadable file fails before any traffic.

### extract

`extract: [{var, from: body_json|body_regex|header|cookie|status, expr, default, required}]`. `expr` is a json path (`data.items.0.id`), a regex with one capture group, or a header or cookie name. A miss stores `default` when one is set, fails the step when `required: true`, and otherwise just leaves the variable unset (a later `{{var}}` that names it then fails the step loudly).

### group

Consecutive steps with the same `group: name` form one transaction. Its duration is the sum of the step response times, think time excluded, reported as `group_duration` and `group_failed` (usable in thresholds; `step` in a group threshold is the group name). A failed step marks the whole group failed.

### metrics and record

Declare custom metrics with `metrics: [{name, kind}]`, kind one of counter, gauge, rate, trend. Feed them from a step with `record: [{metric, from, expr}]`: `from` is `body_json` or `header` (with `expr`), or `duration`, `size`, `status`, `count`. `count` fits a counter or rate. A response with no readable value is reported as a note, not a failure. Thresholds accept the built-ins plus `group_duration`, `group_failed` and every declared metric.

### include

`include: file.yaml` inserts a shared step list. The file is a list of steps or a map with only a `steps:` key. Paths are relative to the file that names them and must stay inside the test file's directory. Includes nest up to 5 levels, one file may be 1 MiB, a cycle is an error. An include step stands alone: only `name` and `group` may sit next to it, and `group` applies to the included steps that have none. File paths inside an included step are relative to that file.

### setup and teardown

`setup` runs once before the workload with its own session; a failed setup step aborts the run before any load starts. Variables its steps extract are copied into every VU. `teardown` runs once after the workload, also after an abort, with up to 30s; a failure is reported as a note, it does not change the verdict. Requests from both are not counted in the load metrics or in the totals, so request counts are lower than the number of requests the target saw. `group` and `record` are not available here.

### scenario fields

`env: {key: value}` sets variables only this scenario's iterations see, after `vars` and setup variables. `pacing: 1s` (closed model only) stretches every iteration to a fixed length by sleeping the remainder. `graceful_stop: 5s` bounds how long in-flight iterations may finish after the workload ends; without it they run to the end. `weight: n` lets several scenarios share one workload: the first scenario with a weight carries the workload, each of its iterations picks a scenario by weight, and the others keep only their steps. Pacing and graceful_stop come from that first scenario for every scenario in the mix. Each iteration draws its scenario at random by weight, so a short run matches the weights only roughly.

### Behaviours worth knowing

- Relative `target.tls` `ca_file`, `cert_file` and `key_file` paths resolve against the directory of the test file, not the working directory. Absolute paths are used as they are.
- `from: status` extracts the status code of the step.
- A closed-model iteration that fails in under 100 ms makes its VU back off (5 ms, doubling to 1 s) before the next one, so a run against a dead or refusing target is throttled (about 70 requests per second in one measured run) and the failures are still counted.
- With HTTP/2 each VU opens its own connection, so a run with many VUs does not multiplex everything on one connection the way a browser would.
- `--pprof 127.0.0.1:PORT` exists on `run` and `serve` only, not on `worker`.

### warmup

`warmup: 5s` discards every sample, check, iteration, group and custom value that starts in the window after the run begins, and rate thresholds use the remaining time. It must be shorter than the longest scenario.

### checks

`status`, `status_in`, `body_contains`, `body_not_contains`, `json_eq`, `latency_lt`, `header_eq`. Fields `kind`, `expr`, `value`.

## Latency

`response`: from the intended start, corrected for queueing. `service`: send to last byte, uncorrected. Failures with no response (timeout, network error) carry no latency sample.

## Exit codes

0 passed, 1 threshold failed, aborted or interrupted, 2 usage or config, 3 not implemented, 4 refused by safety, 5 internal. A threshold on an unknown metric or aggregate fails the run instead of passing silently. A run stopped before its planned end by Ctrl-C or SIGTERM prints `RESULT: interrupted`, exits 1, and writes `interrupted: true` in the `--summary-json` file, so `classload gate` fails it.

## vus together with stages

In a closed workload, `vus` with `stages` is the starting point of the ramp: the first stage ramps from `vus` to its target. Without `vus` the ramp starts at 0. The plan's peak is the largest of `vus` and every stage target.

Think time applies after every step, including the last step of an iteration, so a single-step scenario with think time paces itself like a real user.
