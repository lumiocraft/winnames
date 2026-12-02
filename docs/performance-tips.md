# Performance tips

Every number below was measured with the classload build from this tree, on one machine with 1 CPU, against `classload mock` on the same machine over loopback, with `GET /health` (or `/echo`) as the request, 5 seconds per run, one run per row. The generator and the target shared that CPU, so the figures show how the tool behaves, not how fast it can go. Repeat them on your own machine before you rely on any of them.

## Check the safety cap before you add VUs

`classload run` caps the estimated request rate at 2000 requests per second by default (`-max-rps`). With the cap on, adding VUs to a closed workload added latency and no throughput:

| vus | req/s | response p50 |
| --- | --- | --- |
| 10 | 2000 | 4.9 ms |
| 50 | 2000 | 25.0 ms |
| 200 | 2000 | 100.0 ms |

The p50 is about vus / 2000 s. If your latency grows in step with `vus` and the rate sits flat at a round number, you are looking at the cap, not the target. Raise it with `-max-rps` when you mean to, for a target you own.

## More VUs do not always mean more load

Same request, cap lifted (`-max-rps 1000000`):

| vus | req/s | response p50 |
| --- | --- | --- |
| 1 | 34510 | 0.0 ms |
| 10 | 44506 | 0.2 ms |
| 50 | 34738 | 1.3 ms |
| 200 | 31996 | 5.9 ms |

On this 1-CPU machine the best rate came at 10 VUs. Past that, the generator and the mock fought for the CPU and the rate fell while latency rose. When the generator is the bottleneck, response times include time spent waiting for the generator. Signs: rate drops as VUs rise, and latency rises with no change on the target. Give the generator its own machine and cores, or spread it over workers (`classload worker`).

## Closed and open workloads

A closed workload sends as fast as its VUs allow. An open workload sends at a set rate and does not wait for slow answers.

With `rate: 500` and `vu_pool: 10` the run sent 500 req/s (2500 requests in 5 s). With `rate: 900` and `vu_pool: 2` it sent 900 req/s and reported `1 arrivals dropped (no free VU)` and a warning that the results understate load. Read that warning: when arrivals are dropped, the planned rate was not offered. Raise `vu_pool` or lower `rate`.

## Think time sets the rate of a closed workload

50 VUs with a fixed 100 ms think time sent 491 req/s, close to 50 / 0.1 s = 500. To plan a closed workload, divide VUs by (response time + think time). Think time is what turns "50 VUs" into "about 500 users doing something every 100 ms". Without it, 50 VUs sent 30819 req/s in the same setup.

## Feeders

With the cap lifted, 50 VUs on `/echo?u=x` sent 30819 req/s and 50 VUs reading a feeder row per iteration (`/echo?u={{users.user}}`) sent 29719 req/s, about 3.6% fewer in this one run. I did not repeat the run, so I can not tell this gap from run-to-run noise. Measure your own file before you decide. Feeder values go into the URL as written: write a space as `+` in the CSV.

## What these tests did not measure

Memory use, many thousands of VUs, HTTP/2, TLS, response bodies larger than a few hundred bytes, several CPUs, or a target on another machine.
