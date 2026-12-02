# Cookbook

All recipes target the built-in mock. Start it first with `classload mock` unless the recipe says otherwise. Each one shows the input, the command and the real result.

## 1. A login journey with a token

Input: `examples/login/login.yaml`. Step one posts credentials and extracts `token` from the JSON body. Step two sends it as a bearer header.

```yaml
vars: {user: user1, password: password}
scenarios:
  - name: login-and-read
    workload: {model: closed, vus: 10, duration: 5s}
    steps:
      - name: login
        http:
          method: POST
          path: /login
          headers: {Content-Type: application/json}
          body: '{"user":"{{user}}","password":"{{password}}"}'
        extract:
          - {var: token, from: body_json, expr: token}
        checks: [{kind: status, value: "200"}]
      - name: grades
        http:
          path: /grades
          headers: {Authorization: "Bearer {{token}}"}
        checks: [{kind: status, value: "200"}]
```

```sh
classload run examples/login/login.yaml -v
```

![login journey](img/login-run.png)

`-v` adds the per-step lines. If the extract finds nothing, the iteration stops there and counts as a failure, so a broken login shows up as errors, not as fast fake passes.

## 2. Fixed arrival rate (open model)

A closed workload slows down when the target slows down. An open workload keeps starting 100 iterations per second regardless. Use it to see queueing. Input: `examples/open-model.yaml`.

```yaml
workload: {model: open, rate: 100, duration: 5s, prealloc_vus: 10, vu_pool: 50}
```

Run it against a slower mock:

```sh
classload mock --latency 20ms --error-rate 0.05     # terminal 1
classload run examples/open-model.yaml              # terminal 2
```

![open model](img/open-run.png)

500 iterations in 5 s is the 100/s you asked for. Response p50 is about 21 ms, matching the 20 ms the mock adds. The 28 failures are the mock's 5% errors.

## 3. Catch a regression in CI

Save a baseline, change something, run again, gate on the difference.

```sh
classload run examples/local.yaml --summary-json baseline.json      # healthy mock
classload run examples/local.yaml --summary-json new.json           # mock now slow and flaky
classload gate --summary new.json --baseline baseline.json \
  --regression 'http_req_duration:p(95):+10%'
```

![regression](img/gate-reg.png)

p95 went from 1.2 ms to 21.7 ms, +1653%, limit +10%, exit code 1. The second run itself also fails its own failure-rate threshold:

![failing run](img/slow-run.png)

## 4. See the safety refusal

`examples/refused.yaml` points at `https://staging.internal.example` with no ownership statement.

```sh
classload run examples/refused.yaml; echo $?
```

![refusal](img/refuse.png)

It lists everything missing, sends nothing and exits 4. To run against a system you own, set `safety.i_own_this: true` and `safety.host` in the file, then pass `--yes host:port --allow host`.

## 5. A different user on each iteration (feeder)

Input: `examples/login/login-feeder.yaml` and `examples/login/users.csv` (columns `user,password`, three rows). The feeder is declared once and read as `{{users.user}}`:

```yaml
feeders:
  - {name: users, file: users.csv, format: csv, strategy: circular}
```

Strategies: `queue` (each row once), `circular` (wrap around), `random`. Paths are relative to the test file.

```sh
classload run examples/login/login-feeder.yaml -v
```

![feeder](img/feeder.png)

## 6. Turn a curl command into a test

```sh
classload import curl examples/import-demo.curl --base-url http://localhost:8787 --out imported.yaml
classload run imported.yaml
```

![import](img/import.png)

The importer writes the file, sends nothing, and never fills in `safety.i_own_this`. A remote origin is not written as `base_url` unless you pass `--base-url`, and credentials become `{{NAME}}` placeholders. The generated duration is 10 s, the screenshot run was edited to 3 s. See [importers](importers.md) for HAR, OpenAPI and Postman.

## 7. Watch a run live

```sh
classload mock --latency 15ms --jitter 10ms     # terminal 1
classload serve                                 # terminal 2, http://127.0.0.1:7979
curl -X POST localhost:7979/api/run -H 'Content-Type: application/json' \
  -d '{"test_file":"/abs/path/to/examples/local.yaml"}'
curl localhost:7979/api/state
```

![dashboard](img/dashboard.png)

Screenshot of the real dashboard, taken with headless Chrome 8 seconds into a run started through the API. The form controls on the left are defaults for starting a run from the page; they were not what this run used. Run `classload serve` from a directory whose contents you are happy to have sent in request bodies: pasted YAML that uses `include` or `body_file` resolves file paths against the directory `serve` was started in. Credentials belong in `auth:`, not in custom step headers, which follow redirects to other allowed hosts (recipe 9). `serve` binds to loopback; any other `--listen` address prints a warning because `/api/run` sends traffic.

## 8. Check a target you own for common weaknesses

```sh
classload check http://localhost:8787
```

![check](img/check.png)

`check` sends a small fixed set of requests (36 here) and reports weaknesses with evidence and a fix. It found two on the mock: a low one (no `X-Content-Type-Options` header) and an info one (no rate-limit headers on any response). Exit code 6 means findings at or above `--fail-on` (default `high`); 0 here because neither reaches that level. Long evidence lines are cut in the shot; run it to see them in full. Use `--dry-run` to see every request first. A non-local target needs `--i-own-this`, `--yes host:port` and `--allow host`. Full catalog in [check.md](check.md).

## 9. Credentials with the `auth:` helper

Input: `examples/auth-helper.yaml`. The token comes from the environment, never from the file.

```yaml
auth: {kind: bearer, token: "${CL_TOKEN}"}
```

```sh
CL_TOKEN=s3cret-token-value classload run examples/auth-helper.yaml -v --summary-json run.json
grep -c s3cret-token-value run.json
```

![auth](img/auth.png)

The plan line says `bearer (secrets hidden)`, the run passes, and the token appears nowhere in the summary (count 0). Kinds: `bearer` (`token`), `basic` (`user`, `password`), `api_key` (`header`, `token`) and `oauth2_client_credentials` (`token_url`, `client_id`, `client_secret`, `scope`). `${VAR}` reads the environment; the variable must be set or the run exits 2. The `${VAR:-default}` form is not supported. `examples/auth-basic-apikey.yaml` shows basic auth (run, passes). Only `bearer` and `basic` were run for these docs; `api_key` and `oauth2_client_credentials` were not.

Put credentials here, not in a step's `headers:`. Go copies custom headers when a redirect leads to another allowed host, so a token in a step header can follow the redirect.

## 10. Spread a run over two workers

Everything here is loopback and the built-in mock. Make a token and certificate, start two workers, run from the coordinator.

```sh
classload mock                                                        # terminal 1
classload worker gen --dir cluster                                    # writes token, cert.pem, key.pem
classload worker --listen 127.0.0.1:7071 --token-file cluster/token --id w1   # terminal 2
classload worker --listen 127.0.0.1:7072 --token-file cluster/token --id w2   # terminal 3
classload run examples/local.yaml -v --token-file cluster/token \
  --workers http://127.0.0.1:7071,http://127.0.0.1:7072
```

![cluster](img/cluster.png)

The 20 users were split 10 and 10. The result is merged from each worker's histogram, not averaged: 205 + 209 = 414 requests, skew 0.99 and 1.01 (1.0 means an even share). Each worker runs the safety check again on its own share with its own flags, so the coordinator cannot widen what a worker may reach. A worker off loopback needs `--cert` and `--key`. Details, auto-join and limits: [CLUSTER.md](CLUSTER.md). `classload serve --workers a,b` sends runs started from the dashboard to the same workers.

## 11. Record real traffic, then import it

```sh
classload record --target http://localhost:8787 --out rec.har --duration 6s
# while it runs, send traffic through http://127.0.0.1:8899
classload import har rec.har --base-url http://localhost:8787 --out rec.yaml
```

![record](img/record.png)

During the 6 seconds I sent three requests through the proxy with curl (a page, a login, a grades call). The HAR holds request and response bodies, so treat it as sensitive; the file is written readable by you only. The importer made a 3-step test, kept the recorded gaps as think times, and replaced the login password with a `PASSWORD` placeholder: set it in the environment before running. The recorder only forwards to the origin you name and listens on loopback.

## 12. Resilience checks (L2)

L2 holds slow connections and opens many connections to the target, so it needs two extra flags: `--resilience`, and `--resilience-confirm` with the target host name typed again. Without the confirmation it is refused before anything is sent (exit 4).

```sh
classload check http://localhost:8787 --level L2 --resilience
classload check http://localhost:8787 --level L2 --resilience --resilience-confirm localhost
```

![check L2](img/check-l2.png)

Against the mock, the slow-header and slow-body checks passed (they are not listed as findings), and the connection-limit probe found no per-client limit: 30 simultaneous connections were all answered. The shot trims the fix lines; run it to see them. Defaults: 30 connections per check (hard limit 100), 20 s hold (hard limit 60 s). Details and caps: [check.md](check.md). The load-ramp check `res.overload.degrade` is not in this build.
