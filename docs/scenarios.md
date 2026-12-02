# Scenario files

`internal/scenario` reads a test from YAML or JSON, strictly: an unknown key is an error with its line number. `Validate` returns every problem at once.

## File shape

See `examples/*.yaml`: `auth-cart`, `search-pagination`, `websocket-ticker`, `mixed-workload`, `rate-limit-probe`, `stress-breakpoint`, `upload-multipart` (multipart/form-data against the mock's `/upload`), `graphql-echo` and `grpc-echo`. All only target the built-in mock (`classload mock`; the gRPC example also needs `classload mock --grpc localhost:50051`).

- Durations: `30s`, `5m`, `250ms`, or a bare number meaning seconds.
- `${NAME}` and `${NAME:-default}` read environment variables when the file is loaded. A missing one without default is an error that names the variable and the line.
- Feeder files are relative to the test file and may not leave its folder (a plan that arrives from another machine cannot read arbitrary local files).

## Templates

`{{name}}` in paths, header values, bodies, ws messages and check values. Names come from `vars`, from `extract` in the same scenario, or as `{{feeder.field}}`. An undefined name is an error when validating, and at run time `Render` fails instead of sending a hole.

Built-ins: `{{uuid}}` `{{vu}}` `{{iter}}` `{{timestamp}}` `{{timestamp_ms}}` `{{iso_time}}` `{{random_int LOW HIGH}}` `{{random_string N}}` `{{random_hex N}}` `{{random_email}}` (always @example.test) `{{pick a b c}}` `{{urlencode VAR}}`.

**Feeder values are not URL-encoded automatically.** A value such as `red lamp` placed in a query string as `?q={{terms.q}}` is sent as-is and the server may answer 400. Write `?q={{urlencode terms.q}}` instead.

## Extract and checks

Extract sources: `body_json` (path `data.items.0.id` or `data.items[0].id`), `body_regex` (one group), `header`, `cookie`, `status`.

Checks never abort a run: `status`, `status_in` (`200,201` or `2xx`), `body_contains`, `body_not_contains`, `body_regex`, `json_eq`, `json_exists`, `latency_lt`, `header_eq`, `header_contains`.

## Think time

`fixed` (mean, or min), `uniform` (min..max), `normal` (mean, stddev, clamped to min/max), `exponential` (mean, capped at max).

## Feeders

CSV needs a header line (BOM tolerated); JSON is an array of objects with the same keys. Strategies: `circular` (default), `queue` (each row once, then exhausted), `random` (seeded, repeatable).

## Profiles

`profile: soak | spike | stress | breakpoint` with `vus` (closed) or `rate` (open) as the peak and `duration` as the total time compiles into stages. `breakpoint` needs a threshold with `abort_on_fail: true`. After expansion the file holds only `stages`: soak is 10% ramp, 80% hold, 10% ramp down; spike sits at 10% of the peak for 30% of the duration, jumps to the peak over 5%, holds it for 15%, drops back over 5% and recovers at 10% for the last 45%; stress climbs in five steps and ramps down; breakpoint ramps from 0 to 2x the peak and relies on the abort threshold.
