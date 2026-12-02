# Quickstart

You need Go 1.23 or newer, or a built `classload` binary. Build: `go build -o classload ./cmd/classload`.

## 1. Start the local target

```sh
classload mock
```

It listens on `127.0.0.1:8787` and refuses to bind elsewhere. Useful flags: `--latency 20ms`, `--jitter 10ms`, `--error-rate 0.05`.

## 2. Look at a test before running it

`plan` validates the file, applies the safety check and prints what would run. It sends nothing.

```sh
classload plan examples/local.yaml
```

![plan output](img/qs-plan.png)

`safety allowed` appears because the target is local.

## 3. Run it

```sh
classload run examples/local.yaml --summary-json run.json
```

![run output](img/qs-run.png)

The test file `examples/local.yaml` is 18 lines: a closed workload of 20 virtual users for 5 seconds with a 100-400 ms think time (so about 77 requests per second, not thousands), one `GET /` with a status check, and two thresholds (p95 under 300 ms, failure rate under 1%). The run ends with `RESULT: passed` and exit code 0. A failed threshold gives exit code 1.

## 4. Gate it in CI

```sh
classload gate --summary run.json --threshold 'http_req_duration:p(95)<300'
echo $?
```

Save a good run as your baseline, then fail builds that get slower than it:

```sh
classload gate --summary new.json --baseline run.json --regression 'http_req_duration:p(95):+10%'
```

![regression gate](img/gate-reg.png)

That screenshot compares a run against a mock set to 20 ms latency and 5% errors, so it fails as it should. CI examples for GitHub Actions, GitLab CI and Jenkins are in `examples/ci/`.

## Next

The [cookbook](cookbook.md) has a login journey, an open arrival-rate test and more.
