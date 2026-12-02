# Coming from k6, Locust or JMeter

classload describes a test in a YAML file instead of code. This page maps the ideas you already know to the file. Where classload has no equivalent yet, the table says so. Every snippet is checked by the scenario package tests; run a test with `classload run --dry-run file.yaml` before you send traffic.

## Workload models

| You know | In classload | Notes |
| --- | --- | --- |
| k6 `constant-vus`, Locust fixed users, JMeter thread group | `workload: {model: closed, vus: 50, duration: 5m}` | Each user loops its steps until the time is up. |
| k6 `ramping-vus` `stages`, Locust `LoadTestShape`, JMeter ramp-up | `workload: {model: closed, stages: [{duration: 1m, target: 50}, {duration: 5m, target: 50}, {duration: 1m, target: 0}]}` | Each stage moves linearly to its target. |
| k6 `constant-arrival-rate`, wrk2 `-R` | `workload: {model: open, rate: 100, time_unit: 1s, duration: 5m, vu_pool: 200}` | New iterations start at the rate whatever the response time. This is the model that avoids coordinated omission. |
| k6 `ramping-arrival-rate` | `model: open` with `stages` | Targets are iterations per `time_unit`. |
| k6 `preAllocatedVUs` / `maxVUs` | `vu_pool` (the cap) | When the pool is used up, iterations are dropped and counted. The report shows the count. |
| k6 `shared-iterations`, `per-vu-iterations` | `workload: {model: closed, vus: 5, iterations: 200}`; add `per_vu: true` for per-VU counts | `iterations` ends the workload instead of `duration`. |
| k6 `startTime` | `start_after: 10s` | Delays the workload inside the run. |
| Spike, soak, stress, breakpoint scripts | `profile: spike`, `soak`, `stress`, `breakpoint` | A one-line preset that compiles into stages. `vus` or `rate` is the peak, `duration` the total. |
| Several scenarios side by side | several entries under `scenarios:` | Each has its own workload. Weights and start offsets are waiting for the spec. |

## Steps, data and correlation

| You know | In classload |
| --- | --- |
| k6 `http.get(url)` | a step: `- name: home` + `http: {path: /}` |
| `http.post(url, body, {headers})` | `http: {method: POST, path: /login, headers: {...}, body: '...'}` |
| JS template strings | `{{name}}` inside path, headers and body |
| `check(res, {...})` | `checks:` on the step. A failed check is counted and never aborts the run |
| `sleep(1)`, Locust `wait_time`, JMeter timers | `think:` on the scenario or the step: `fixed`, `uniform`, `normal`, `exponential` |
| `res.json('data.token')`, JMeter JSON Extractor, Locust `response.json()` | `extract: [{var: token, from: body_json, expr: data.token}]` |
| JMeter Regular Expression Extractor | `from: body_regex`, `expr:` with one `(group)` |
| `res.headers[...]`, `res.cookies` | `from: header` or `from: cookie` |
| `SharedArray`, JMeter CSV Data Set Config, Locust test data | `feeders:` with a CSV or JSON file, read as `{{users.email}}` |
| `uuidv4()`, JMeter `__UUID`, `__Random` | `{{uuid}}`, `{{random_int 1 100}}`, `{{random_string 12}}` |
| Per-user cookies | automatic, one jar per virtual user |
| `thresholds` | `thresholds:` list, with `abort_on_fail` to stop the run |
| `options.thresholds` on a tag | `scenario:` and `step:` on the threshold |
| `group()`, JMeter Transaction Controller | steps are timed one by one; named groups are waiting for the spec |
| `setup()` / `teardown()`, JMeter setUp Thread Group | waiting for the spec |
| Custom metrics (Counter, Trend) | waiting for the spec |
| JS or Groovy logic: loops, if, functions | not supported. Express logic with steps, feeders and extracted values; classload has no scripting language in the file |
| JMeter GUI, BeanShell, JDBC, JMS, LDAP | not supported |

## What changes in how you think

- **A step is one request.** There is no code between steps. A login followed by a call that needs the token is two steps with an `extract` on the first.
- **Undefined means error.** `{{token}}` that nothing defines stops `Validate` before a single request is sent. At run time a failed extract is recorded as a failure on that step, so you see it in the report.
- **Checks do not stop the run.** Thresholds do, and only when you set `abort_on_fail`.
- **Safety is part of the file.** Any target that is not on this machine needs `safety: {i_own_this: true, host: example.org:443}` in the file and the same host on the command line. `classload` refuses to start otherwise.

## Moving a real script

1. List the requests one user makes in order. Each becomes a step.
2. Find the values that come from a response and go into a later request. Add an `extract` and use `{{name}}`.
3. Move the user list to a CSV file next to the YAML and add a `feeders:` entry.
4. Pick the model. If you are measuring a service whose clients arrive on their own schedule, use `open`. If you are modelling a fixed crowd of people clicking, use `closed`.
5. Copy your pass/fail rules into `thresholds:`.
6. Run `--dry-run`, then run it against a local mock or a system you own.

The importers (`classload import har|curl|openapi|postman`) produce this file shape, so you can start from a recording and edit.

## Fields the file format knows but this build does not run yet

These parse and are checked for wrong values, then the loader refuses the file with a line such as `auth is in the spec but this build does not run it yet`. Nothing is ignored silently. Each moves to the tables above when it runs.

| From k6, Locust, JMeter | classload field | Notes |
| --- | --- | --- |
| k6 `setup()` / `teardown()`, JMeter setUp / tearDown thread groups | `setup:` / `teardown:` step lists | Once per run. Extracted values become shared variables. |
| k6 custom `Trend`, `Counter`, `Gauge`, `Rate` | `metrics: [{name, kind}]` and `record:` on a step | Thresholds may name a declared metric. |
| k6 `group()`, JMeter transaction controller | `group:` on a step | Step metrics roll up under it. |
| Scenario weights (Locust `weight`, k6 split by `vus`) | `weight:` on a scenario | |
| Locust `wait_time = constant_pacing`, k6 `sleep` to fill an iteration | `pacing:` | Closed model only. |
| k6 `gracefulStop`, `gracefulRampDown` | `graceful_stop:` | |
| k6 `http.batch`-style form posts, `http.file` | `form:`, `multipart:`, `body_file:` on an HTTP step | One body kind per step. |
| JMeter HTTP Authorization Manager, Locust `client.auth` | `auth: {kind: bearer, basic, api_key, oauth2_client_credentials}` | |
| JMeter regex extractor default value, "required" | `default:` and `required:` on an extract | |
| JMeter Include Controller, Module Controller | `include:` on a step | Path inside the test file's folder. |
| k6 `insecureSkipTLSVerify`, `tlsAuth`, `maxRedirects`, `hosts` | `target.tls`, `max_redirects`, `follow_redirects`, `resolve` | |
