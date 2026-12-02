# classload

Load and stress testing for systems you own. One static Go binary, tests as YAML files, pass/fail exit codes for CI. HTTP, WebSocket, GraphQL and gRPC steps.

```sh
classload mock                         # terminal 1: a local target, nothing leaves your machine
classload run examples/local.yaml      # terminal 2: 20 virtual users for 5 seconds
```

![A passing run](docs/img/qs-run.png)

Output shows latency twice: **response** (measured from when the request was due to start, which counts queueing) and **service** (send to last byte). They differ when the target falls behind. See [reference](docs/reference.md#latency).

## Safety first

classload only sends traffic to `localhost` unless you say otherwise, and saying otherwise takes three separate confirmations: `safety.i_own_this: true` and `safety.host` in the test file, `--yes <host:port>` on the command line, and `--allow <host>`. Hard caps (1000 VUs, 1000 iterations/s, 2000 requests/s, 1 hour) lift only with an explicit flag. There is no default config for any real site. Test only systems you own or have written permission to test.

![A refused run](docs/img/refuse.png)

## Docs

- [Quickstart](docs/quickstart.md): first run, thresholds, CI gate in five minutes
- [Scenarios](docs/scenarios.md), [templates](docs/templates.md), [mock](docs/mock.md), [check](docs/check.md), [migration](docs/migration.md), [performance tips](docs/performance-tips.md)
- [Reference](docs/reference.md): every command, flag, test-file field, check and metric
- [Cookbook](docs/cookbook.md): login journey, feeders, open arrival rate, regression gate, curl import, live dashboard, security check
- [FAQ](docs/faq.md): coordinated omission, exit codes, what classload does not do
- [Importers](docs/importers.md), [Cluster](docs/CLUSTER.md)
- [Changelog](CHANGELOG.md)
- [Architecture](docs/ARCHITECTURE.md), [feature status](docs/parity.md)

Every command and output in these docs was run against the built-in mock. Docs list only what runs in the current build; see "Status of this build" in the reference.

## What it will not do

Managed multi-region cloud load zones, SAP/Citrix/RDP/Oracle protocols, real-browser load at scale, millions of managed VUs, vendor support. If you need those, use a paid product.
