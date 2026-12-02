# CI gating

`classload gate` turns a run summary into an exit code.

```sh
classload gate --summary run.json \
  --threshold 'http_req_duration:p(95)<500' \
  --threshold 'http_req_failed:rate<0.01' \
  --baseline baseline.json \
  --regression 'http_req_duration:p(95):+10%' \
  --regression 'iterations:rate:-5%' \
  --junit junit.xml
```

Statistics: `avg min max med count rate p(90) p(95) p(99) p(99.9)`. Operators: `< <= > >= == !=`.
A metric that is not in the run fails its rule, so a typo cannot pass the gate.

Regression rules compare to a baseline run. `+10%` means the value may rise 10% (latency, errors).
`-5%` means it may drop 5% (throughput).

| Exit | Meaning |
|---|---|
| 0 | all rules pass |
| 1 | a threshold failed, a regression against the baseline, or the run was interrupted (`interrupted: true` in the summary: Ctrl-C or SIGTERM before the planned end). The printed line says which |
| 2 | bad usage, missing or unreadable file |

`--github` adds `::error` annotations and a step summary table. Examples for GitHub Actions
(`action.yml` at the repo root), GitLab CI and Jenkins are in `examples/ci/`.

## More

- Tag-scoped rules: `--threshold 'http_req_duration{endpoint:login}:p(95)<300'` (the engine emits tagged sub-metrics under that exact key).
- Abort on fail: `--threshold 'http_req_failed:abort rate<0.05'`. The engine uses `ci.Live` to stop the run once a rule has failed past a grace period and enough samples exist.
- `--webhook URL` posts the verdict (Slack-style JSON). A failing webhook never changes the exit code.
- `--prometheus file` writes Prometheus text format.

## Run history

```sh
classload runs save run.json      # stores it under ~/.classload/runs (or $CLASSLOAD_HOME/runs)
classload runs list [name]        # newest first, * marks the baseline
classload runs pin <id|latest>    # mark the baseline
classload runs show <ref>
classload runs compare baseline latest   # JSON diff with delta, percent and better/worse per statistic
```

`ref` is an id, a unique prefix, `latest` or `baseline`. Runs are never overwritten or deleted.

## Docker

`docker build -t classload-gate .` builds a distroless image with the gate and run store. Local build only; nothing is pushed.
