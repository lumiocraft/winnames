# dashboard

Embedded live web UI (one `index.html`, no dependencies, no network calls) and its server.

- Contract: `GET /events` (SSE), `/api/state`, `/api/result`, `POST /api/run` (`{"yaml": ...}` or `{"test_file": ...}`), `POST /api/stop`. The CLI passes a `Controller` to `dashboard.New`; the engine feeds `Server.Publish`.
- The UI builds the test YAML from its controls and shows it in the "Test file" panel. For a non-local target it asks the user to type the host and writes `safety.i_own_this` and `safety.host`; `Controller.Start` must still run `safety.Check` and return `ErrRefused`/`ErrInvalid`.
- Handler guards: loopback Host only (plus an explicit `--listen` host), JSON content type and same-origin on writes, 1 MB body cap.
- Without an engine (opened as a file, or no `/api/state`) the page runs a labelled simulator; its numbers are generated, and runs saved from it are marked "simulated".
- Optional `Event` extras the UI draws when present: `codes`, `hist`, `p95_service`, `warn`. `dropped > 0` shows a generator-saturation warning.
- Tested: `go test ./internal/dashboard` (host guard, content type/origin, status mapping, SSE replay and live, slow subscriber, shutdown). UI exercised in headless Chrome on Linux against a throwaway fake controller. Not tested: other browsers, real engine, mobile.

## Also in the UI
Light and dark theme (follows the system, `t` toggles, stored in the browser), print stylesheet (prints light), Compare tab (two runs from the browser history: metric table with change, regression verdict, p95 overlay), shortcuts help (`?`), live VU adjust when the controller implements `Adjuster` (otherwise the UI says so once), service-vs-response p95 side by side when `Event.p95_service` is sent. Layout tested down to 390 px wide with no horizontal overflow.
