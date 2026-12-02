# Scenario templates

Eight ready-to-run tests. They only target the built-in mock (`classload mock`, http://localhost:8787). Copy one with `classload init <name>` (when available) or from `internal/templates/library/`, and run it with `classload run <file>`.

| Template | What it does | Status on the mock |
| --- | --- | --- |
| [login](#login) | Each virtual user signs in with a row from `data/users.csv`, keeps the token and reads a protected page. | verified |
| [checkout](#checkout) | Weighted open-model mix: 70% browse, 30% sign in, add to cart and pay. | verified |
| [rest-crud](#rest-crud) | Create, read, update and delete one item per iteration against the mock item store. | verified |
| [websocket-chat](#websocket-chat) | Each VU opens one long-lived WebSocket, sends messages and expects the echo. | runs against the mock `/ws` echo |
| [spike](#spike) | Steady load, a sudden 10x jump, then back. Shows how fast the target recovers. | verified |
| [soak](#soak) | Moderate load held for a long time. Demo length is 3 minutes; change the stage durations for a real soak. | verified |
| [stress](#stress) | Climb in steps past expected traffic to see where it bends. | verified |
| [breakpoint](#breakpoint) | Raise the arrival rate until a threshold with `abort_on_fail` trips. Runs against the mock rate-limited route (50 req/s per client). | verified (aborts at the knee as designed) |

## When to use which

| You want to know | Use | Load shape | Run it |
| --- | --- | --- | --- |
| Does sign-in still work and stay fast? | `login` | 10 VUs, with think time | every pull request |
| Did an API change break create/read/update/delete? | `rest-crud` | 15 VUs, 4 steps | every pull request |
| Does a mixed shopper journey hold up at a realistic rate? | `checkout` | open model, 14 + 6 iterations/s, 70/30 mix | every pull request or before a release |
| How fast does it recover after a burst? | `spike` | 20/s, jump to 200/s for 15 s, back | nightly |
| Does it leak or slow down over time? | `soak` | 30 VUs held (demo 3 min, use hours for real) | nightly or weekly |
| Where does it start to bend? | `stress` | steps from 50/s to 300/s | nightly or before a release |
| What rate can it hold before it breaks? | `breakpoint` | ramp until a threshold aborts the run | before capacity planning, not on every commit |
| Do many long-lived connections hold up? | `websocket-chat` | 25 VUs, one connection each | every pull request |

Closed-model templates (`login`, `rest-crud`, `soak`, `websocket-chat`) fix the number of users, so the request rate falls when the target slows down. Open-model templates (`checkout`, `spike`, `stress`, `breakpoint`) fix the arrival rate, so a slow target shows up as higher latency measured from the intended start time. Use the open model when you care about what users would experience at a given traffic level.

## CI example per template

[`examples/ci/classload-templates.yml`](../examples/ci/classload-templates.yml) is a complete GitHub Actions workflow. It builds classload, starts the mock, runs the template, then runs `classload gate` with thresholds and a regression check against the baseline saved from the last run on `main`, and uploads the JSON summary and a JUnit file. The exit codes: `classload run` returns 1 when a threshold written in the template fails; `classload gate` returns 1 for a failed threshold or regression and 2 for bad usage.

The gate lines each template uses. The syntax was run against the mock for `login` and `rest-crud` (pass, fail and baseline regression cases); the other rows reuse the same syntax and the thresholds each template already passes with:

| Template | Gate thresholds | Regression rule | Schedule |
| --- | --- | --- | --- |
| `login` | `http_req_duration:p(95)<400`, `http_req_failed:rate<0.01` | `http_req_duration:p95:+25%` | pull request |
| `rest-crud` | `http_req_duration:p(95)<300`, `http_req_failed:rate<0.01` | `http_req_duration:p95:+25%` | pull request |
| `checkout` | `http_req_duration:p(99)<800`, `http_req_failed:rate<0.01` | `http_req_duration:p95:+25%` | pull request |
| `spike` | `http_req_duration:p(99)<1000`, `http_req_failed:rate<0.05` | `http_req_duration:p95:+25%` | nightly |
| `stress` | `http_req_failed:rate<0.1` | none: the run is meant to approach the limit | nightly |
| `soak` | `http_req_duration:p(95)<300`, `http_req_failed:rate<0.01` | `http_req_duration:p95:+10%` | nightly or weekly, with the stage durations raised |
| `breakpoint` | none in the gate: the run ends by design when its `abort_on_fail` threshold trips, so exit code 1 is the expected outcome | none | manual |

The workflow matrix covers the five templates that are meant to pass. Keep `soak` and `breakpoint` in their own scheduled or manual workflows, because a soak takes hours and a breakpoint run is expected to end with an abort.

To gate your own system, copy a template, change `target.base_url`, and add the safety statement and the allowlist flags that classload requires for any target that is not local. Only test systems you own or have written permission to test.

## login

Each virtual user signs in with a row from `data/users.csv`, keeps the token and reads a protected page.

1. The scenario file.

![login scenario](img/templates/login-1-scenario.png)

2. Plan and live progress: `classload run login.yaml`.

![login run](img/templates/login-2-run.png)

3. The result and thresholds.

![login result](img/templates/login-3-result.png)


## checkout

Weighted open-model mix: 70% browse, 30% sign in, add to cart and pay.

1. The scenario file.

![checkout scenario](img/templates/checkout-1-scenario.png)

2. Plan and live progress: `classload run checkout.yaml`.

![checkout run](img/templates/checkout-2-run.png)

3. The result and thresholds.

![checkout result](img/templates/checkout-3-result.png)


## rest-crud

Create, read, update and delete one item per iteration against the mock item store.

1. The scenario file.

![rest-crud scenario](img/templates/rest-crud-1-scenario.png)

2. Plan and live progress: `classload run rest-crud.yaml`.

![rest-crud run](img/templates/rest-crud-2-run.png)

3. The result and thresholds.

![rest-crud result](img/templates/rest-crud-3-result.png)


## spike

Steady load, a sudden 10x jump, then back. Shows how fast the target recovers.

1. The scenario file.

![spike scenario](img/templates/spike-1-scenario.png)

2. Plan and live progress: `classload run spike.yaml`.

![spike run](img/templates/spike-2-run.png)

3. The result and thresholds.

![spike result](img/templates/spike-3-result.png)


## soak

Moderate load held for a long time. Demo length is 3 minutes; change the stage durations for a real soak.

1. The scenario file.

![soak scenario](img/templates/soak-1-scenario.png)

2. Plan and live progress: `classload run soak.yaml`.

![soak run](img/templates/soak-2-run.png)

3. The result and thresholds.

![soak result](img/templates/soak-3-result.png)


## stress

Climb in steps past expected traffic to see where it bends.

1. The scenario file.

![stress scenario](img/templates/stress-1-scenario.png)

2. Plan and live progress: `classload run stress.yaml`.

![stress run](img/templates/stress-2-run.png)

3. The result and thresholds.

![stress result](img/templates/stress-3-result.png)


## breakpoint

Raise the arrival rate until a threshold with `abort_on_fail` trips. Runs against the mock rate-limited route (50 req/s per client).

1. The scenario file.

![breakpoint scenario](img/templates/breakpoint-1-scenario.png)

2. Plan and live progress: `classload run breakpoint.yaml`.

![breakpoint run](img/templates/breakpoint-2-run.png)

3. The result and thresholds.

![breakpoint result](img/templates/breakpoint-3-result.png)


## websocket-chat

Each VU opens one WebSocket, says hello and checks the echo. Runs 30 seconds.

1. The scenario file.

![websocket-chat scenario](img/templates/websocket-chat-1-scenario.png)

2. Plan and live progress: `classload run websocket-chat.yaml`.

![websocket-chat run](img/templates/websocket-chat-2-run.png)

3. The result and thresholds.

![websocket-chat result](img/templates/websocket-chat-3-result.png)
