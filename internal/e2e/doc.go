// Package e2e holds the mock-based end-to-end test plan the engine has to
// pass. It has no non-test code. Every test runs a real spec.Test through
// engine.Run against the local mock servers (loopback only, never a real
// site) and checks the result against numbers the mock itself reports.
//
// While engine.Run still returns ErrNotImplemented the whole plan skips, so
// `go test ./...` stays green on the skeleton and turns into a gate the day
// the engine lands. See PLAN.md for the list of cases and what each proves.
package e2e
