# Changelog

Draft. No release has been cut; version strings are development builds. Nothing here is tagged or published.

## 0.1.0-dev (unreleased)

### Added
- Engine: closed, open and staged workloads (`stages`, `profile`), `iterations`, `per_vu`, `start_after`, scenario `weight`, `pacing`, `graceful_stop`, `env`, `warmup`, dropped-iteration reporting, `vu_pool`.
- Steps: HTTP (form, multipart, `body_file`), WebSocket, `extract` (json path, regex, header, cookie, `default`, `required`), checks, `group` transactions, custom metrics with `record`, `include`, `setup` and `teardown`, think-time kinds.
- Feeders (CSV, JSON; queue, circular, random).
- Latency reported twice: response (from the intended start) and service (send to last byte).
- Thresholds with `abort_on_fail`; a run where every request failed now fails.
- CLI: `run`, `plan`, `mock`, `serve`, `import` (HAR, curl, OpenAPI, Postman), `record`, `gate`, `runs`, `compare`, `check`, `worker`.
- `gate`: thresholds, baseline regression, JUnit, Prometheus text, GitHub annotations, webhook.
- Live dashboard (SSE) with start and stop through the API.
- Cluster workers with token and certificate.
- `classload check`: 47 security and resilience checks, L0, L1 and L2 (resilience, with typed confirmation); optional `--smart`/`--ai` assist that never lowers coverage, and a bounded `--agent` verification loop whose probes confirm or contradict findings.
- Safety: ownership confirmation, allowlist, blocklist, hard caps lifted only by flags, redaction of secrets.
- Local mock target with latency, jitter, error rate, auth, rate limit, WebSocket.
- Docs: README, quickstart, reference, cookbook, FAQ, with real output.

### Known gaps
- `init`, reports written by `run`, `auth:` helper.
- Parity ledger rows are not all updated.
