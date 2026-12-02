# FAQ

**Why two latency lines?** Response latency starts at the moment a request was due. If the target stalls, requests queue behind it and response latency shows that. Service latency starts at send, so it hides queueing. Closed workloads wait for each reply so they cannot show queueing; use an open workload when you care.

**What do the exit codes mean?** 0 passed, 1 a threshold failed, the run was aborted, or it was interrupted, 2 usage or config error, 3 not implemented, 4 refused by safety, 5 internal error. `gate` uses 0, 1, 2.

**Can I test a real site?** Only one you own or have written permission to test. Set `safety.i_own_this` and `safety.host` in the file and pass `--yes` and `--allow`. Examples and templates only target the local mock.

**Can I raise the caps?** Yes, only on the command line: `--max-vus`, `--max-rate`, `--max-rps`, `--max-time`. A test file cannot raise them.

**Does it keep my secrets out of output?** Authorization, Cookie, Set-Cookie, tokens and API keys in query strings are redacted in logs and reports (`internal/safety/redact_test.go` covers it).

**How do I use it in CI?** `classload run ... --summary-json run.json` then `classload gate`. See `examples/ci/`.

**Is it faster than tool X?** No claim is made. Numbers in these docs are from a loopback mock and measure the mock as much as the tool. See `docs/parity.md` for which features are verified.

**Where do I put credentials?** In the `auth:` block with `${VAR}` placeholders, not in step `headers:`. Go copies custom request headers when a redirect leads to another allowed host, so a token in a step header can follow the redirect. See [cookbook recipe 9](cookbook.md).

**What is missing?** See "Status of this build" in the reference.
