# Architecture

One Go module `github.com/lumiocraft/classload`, one binary `cmd/classload`. Dependencies: see NOTICE.md (add yaml.v3 and coder/websocket with `go get` when you first import them, then `go mod tidy`).

| Package | Owner | Job |
| --- | --- | --- |
| internal/spec | engine lead | Data model of a test. Everyone reads it. Change it only through the lead. |
| internal/metrics | engine lead | Sample, Store (HDR histograms, time series). Done and tested. |
| internal/safety | engine lead | Ownership, allowlist, blocklist, caps. Done and tested. Redaction and dry-run go here as new files. |
| internal/proto | engine lead | Transport interface and Session. |
| internal/engine | engine lead | Run(ctx, Config) with closed, open, staged workloads. |
| internal/httpx | HTTP builder | proto.Transport for http/1.1 and h2. |
| internal/wsx | WebSocket builder | proto.Transport for ws. |
| internal/scenario | scenarios builder | YAML/JSON loader, validation, presets, feeders. |
| internal/importer | importers builder | HAR, curl, OpenAPI, Postman. |
| internal/report | report builder | Build RunDoc, HTML/JSON/CSV/JUnit writers, Diff. |
| internal/dashboard | dashboard builder | SSE server and embedded `index.html` (go:embed). |
| internal/cluster | cluster builder | Coordinator, worker, histogram merge. |
| internal/mock | mock builder | Local target server. |
| cmd/classload | CLI builder | Flags and subcommands; wires the packages. |

## Rules for every package

- Import only downwards: cmd -> engine/report/dashboard/cluster/importer/scenario -> proto/metrics/safety/spec. No package imports cmd. report and cluster may import engine; engine never imports them.
- Nothing sends traffic before `safety.Check` has returned no problems. Transports refuse hosts that `safety.AllowedRequestHost` rejects, including after redirects.
- Latency is always recorded twice: service (End-Start) and response (End-Intended). Reports show both, labelled.
- Failures with no response (timeout, network) carry no latency sample.
- No default config for a real site. Examples target `localhost` and the mock only.
- Secrets (Authorization, Cookie, Set-Cookie, tokens, API keys in query strings) are redacted in logs and reports.
- Tests: `go vet ./... && GOOS=windows go vet ./... && go test ./...` must pass before you hand anything over.

## Exit codes

0 run passed, 1 a threshold failed or the run was aborted, 2 usage or config error, 3 not implemented, 4 refused by safety, 5 internal error.

## Live and report shapes

`dashboard.Event` (SSE, about 1 Hz) and `report.RunDoc` (run-JSON) are defined in their packages and are the contract with the UI and the HTML report.
