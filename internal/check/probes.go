package check

import (
	"context"
	"fmt"
	"strings"

	"github.com/lumiocraft/classload/internal/safety"
)

// Verification probes for the agent loop (`check --agent`). A probe is a
// fixed Go template: it builds its request from constant strings plus values
// the owner already passed (--path, --api-path, --login-url, --redirect-url),
// sends it through the one gated door (run.send: host allowlist, method
// allowlist, DNS pin, budget), and judges the response in Go. The planner,
// model or rules, can only name probe IDs; it never sees a response and never
// judges one. Probes never carry cookies or Authorization, and a TRACE probe
// records only a boolean and a status, never the echoed bytes.

// Verdict is what a probe says about its finding.
type Verdict string

const (
	ProbeConfirmed     Verdict = "confirmed"
	ProbeNotReproduced Verdict = "not-reproduced"
	ProbeInconclusive  Verdict = "inconclusive"
)

// ProbeDef is one probe template.
type ProbeDef struct {
	ID       string   // probe.* identifier the planner may name
	For      []string // finding IDs it can verify
	Requests int      // worst-case request cost, reserved before anything is sent
	run      func(ctx context.Context, r *run, f *Finding) (Verdict, string)
}

// Probes is the fixed menu. Nothing outside this list can ever be probed.
var Probes []ProbeDef

func init() {
	Probes = []ProbeDef{
		{ID: "probe.repeat-path", Requests: 1, run: probeRepeatPath,
			For: []string{"hdr.csp.missing", "hdr.nosniff.missing", "hdr.framing.missing", "hdr.referrer.missing",
				"hdr.permissions.missing", "hdr.hsts.missing", "hdr.cache.sensitive", "hdr.banner.version", "hdr.ratelimit.missing"}},
		{ID: "probe.cors-second-origin", Requests: 1, run: probeCORSSecondOrigin,
			For: []string{"cors.reflect.credentials", "cors.wildcard.credentials", "cors.origin.match.loose"}},
		{ID: "probe.cors-null-origin", Requests: 1, run: probeCORSNull,
			For: []string{"cors.null.origin"}},
		{ID: "probe.options-endpoint", Requests: 1, run: probeOptions,
			For: []string{"exp.methods.options", "cors.preflight.open"}},
		{ID: "probe.trace-second-path", Requests: 1, run: probeTrace,
			For: []string{"exp.trace.enabled"}},
		{ID: "probe.redirect-variant", Requests: 1, run: probeRedirect,
			For: []string{"redir.open"}},
		{ID: "probe.login-empty-form", Requests: 1, run: probeLoginEmpty,
			For: []string{"auth.enum.response"}},
	}
}

// ProbeByID returns the template or nil.
func ProbeByID(id string) *ProbeDef {
	for i := range Probes {
		if Probes[i].ID == id {
			return &Probes[i]
		}
	}
	return nil
}

// ProbesFor lists the probe IDs that can verify a finding, in menu order.
func ProbesFor(findingID string) []string {
	var out []string
	for _, p := range Probes {
		for _, f := range p.For {
			if f == findingID {
				out = append(out, p.ID)
				break
			}
		}
	}
	return out
}

// RunProbe runs one verification probe against one finding and applies the
// verdict: "confirmed" raises confidence to Certain and appends the fresh
// evidence; "not-reproduced" only appends a note line, it never lowers
// confidence or severity. ran is false when nothing was sent (unknown probe,
// no such finding, repeat, budget). Each (probe, finding) pair runs at most
// once per session. Probes never run below L1: the agent cannot raise the
// level of a run.
func (s *Session) RunProbe(ctx context.Context, probeID, findingID string) (verdict Verdict, ran bool, detail string) {
	p := ProbeByID(probeID)
	if p == nil {
		return ProbeInconclusive, false, "unknown probe"
	}
	if s.r.opts.MaxLevel < L1 {
		return ProbeInconclusive, false, "agent probes need level L1"
	}
	if s.BudgetLeft() < p.Requests {
		return ProbeInconclusive, false, "budget left is below the probe cost"
	}
	key := probeID + "|" + findingID
	if s.probed[key] {
		return ProbeInconclusive, false, "probe already run for this finding"
	}
	var f *Finding
	for i := range s.res.Findings {
		if s.res.Findings[i].ID == findingID {
			f = &s.res.Findings[i]
			break
		}
	}
	if f == nil {
		return ProbeInconclusive, false, "no such finding"
	}
	ok := false
	for _, id := range p.For {
		if id == findingID {
			ok = true
		}
	}
	if !ok {
		return ProbeInconclusive, false, "probe does not verify this finding"
	}
	s.probed[key] = true
	v, ev := p.run(ctx, s.r, f)
	ev = safety.RedactText(ev)
	switch v {
	case ProbeConfirmed:
		f.Confidence = Certain
		f.Verified = "confirmed"
		if strings.HasPrefix(f.ID, "hdr.") {
			// A repeat fetch of the same header proves it is stable, not that
			// it is exploitable.
			f.Verified = "reproduced"
		}
		f.Evidence = appendEvidence(f.Evidence, "verified by "+probeID+": "+ev)
	case ProbeNotReproduced:
		f.Verified = "not-reproduced"
		f.Evidence = appendEvidence(f.Evidence, "not reproduced by "+probeID)
	}
	return v, true, ev
}

func appendEvidence(ev, add string) string {
	if add == "" {
		return ev
	}
	if ev != "" {
		ev += "; "
	}
	ev += add
	if len(ev) > 512 {
		ev = ev[:512] + "..."
	}
	return ev
}

// repeatHeader maps a header-absence finding to the header whose absence a
// fresh fetch should reproduce.
var repeatHeader = map[string][]string{
	"hdr.csp.missing":         {"Content-Security-Policy"},
	"hdr.nosniff.missing":     {"X-Content-Type-Options"},
	"hdr.framing.missing":     {"X-Frame-Options", "Content-Security-Policy"},
	"hdr.referrer.missing":    {"Referrer-Policy"},
	"hdr.permissions.missing": {"Permissions-Policy"},
	"hdr.hsts.missing":        {"Strict-Transport-Security"},
}

// probeRepeatPath re-fetches the first configured page and checks the absent
// header is still absent.
func probeRepeatPath(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	path := "/"
	if len(r.opts.Inputs.Paths) > 0 {
		path = r.opts.Inputs.Paths[0]
	}
	x := r.try(ctx, req{Method: "GET", URL: r.abs(path).String()})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "repeat fetch failed"
	}
	switch f.ID {
	case "hdr.banner.version":
		v := x.Header.Get("Server") + " " + x.Header.Get("X-Powered-By")
		for _, c := range v {
			if c >= '0' && c <= '9' {
				return ProbeConfirmed, "banner still shows a version on a repeat fetch"
			}
		}
		return ProbeNotReproduced, ""
	case "hdr.cache.sensitive":
		// The finding fires on a weak Cache-Control too, not only on a missing
		// one, so the absence test used for the other headers would lie here.
		cc := strings.ToLower(x.Header.Get("Cache-Control"))
		if !strings.Contains(cc, "no-store") && !strings.Contains(cc, "private") && !strings.Contains(cc, "no-cache") {
			return ProbeConfirmed, "Cache-Control still allows caching on a repeat fetch"
		}
		return ProbeNotReproduced, ""
	case "hdr.ratelimit.missing":
		for k := range x.Header {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "ratelimit") || strings.HasPrefix(lk, "x-ratelimit") || lk == "retry-after" {
				return ProbeNotReproduced, ""
			}
		}
		return ProbeConfirmed, "still no rate-limit headers on a repeat fetch"
	case "hdr.framing.missing":
		if x.Header.Get("X-Frame-Options") == "" && !strings.Contains(strings.ToLower(x.Header.Get("Content-Security-Policy")), "frame-ancestors") {
			return ProbeConfirmed, "still no X-Frame-Options or frame-ancestors on a repeat fetch"
		}
		return ProbeNotReproduced, ""
	default:
		hs := repeatHeader[f.ID]
		if len(hs) == 0 {
			// Menu and map drifted: say nothing rather than panic or lie.
			return ProbeInconclusive, "no repeat rule for this finding"
		}
		for _, h := range hs {
			if x.Header.Get(h) != "" {
				return ProbeNotReproduced, ""
			}
		}
		return ProbeConfirmed, hs[0] + " still absent on a repeat fetch"
	}
}

// corsProbePath picks the endpoint CORS checks used: the API path when set.
func corsProbePath(r *run) string {
	if r.opts.Inputs.APIPath != "" {
		return r.opts.Inputs.APIPath
	}
	return "/"
}

// probeCORSSecondOrigin repeats the CORS probe with a second fixed Origin.
func probeCORSSecondOrigin(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	const origin = "https://classload-check.invalid"
	x := r.try(ctx, req{Method: "GET", URL: r.abs(corsProbePath(r)).String(), Header: map[string]string{"Origin": origin}})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	acao := x.Header.Get("Access-Control-Allow-Origin")
	acac := strings.EqualFold(x.Header.Get("Access-Control-Allow-Credentials"), "true")
	switch f.ID {
	case "cors.reflect.credentials":
		if acao == origin && acac {
			return ProbeConfirmed, "the second origin is also reflected with credentials"
		}
	case "cors.wildcard.credentials":
		if acao == "*" && acac {
			return ProbeConfirmed, "wildcard origin with credentials seen again"
		}
	case "cors.origin.match.loose":
		if acao == origin {
			return ProbeConfirmed, "an origin outside every allowlist is still reflected"
		}
	}
	return ProbeNotReproduced, ""
}

// probeCORSNull repeats the null-origin probe.
func probeCORSNull(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	x := r.try(ctx, req{Method: "GET", URL: r.abs(corsProbePath(r)).String(), Header: map[string]string{"Origin": "null"}})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	if acao := x.Header.Get("Access-Control-Allow-Origin"); acao == "null" || acao == "*" {
		return ProbeConfirmed, "null origin accepted again"
	}
	return ProbeNotReproduced, ""
}

// probeOptions repeats the OPTIONS probe on the named API endpoint.
func probeOptions(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	if r.opts.Inputs.APIPath == "" {
		return ProbeInconclusive, "needs --api-path"
	}
	q := req{Method: "OPTIONS", URL: r.abs(r.opts.Inputs.APIPath).String()}
	if f.ID == "cors.preflight.open" {
		q.Header = map[string]string{"Origin": "https://classload-check.invalid", "Access-Control-Request-Method": "POST"}
	}
	x := r.try(ctx, q)
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	switch f.ID {
	case "exp.methods.options":
		allow := strings.ToUpper(x.Header.Get("Allow"))
		for _, m := range []string{"PUT", "DELETE", "TRACE", "CONNECT"} {
			if strings.Contains(allow, m) {
				return ProbeConfirmed, "Allow still lists " + m
			}
		}
	case "cors.preflight.open":
		if acao := x.Header.Get("Access-Control-Allow-Origin"); acao == "*" || acao == "https://classload-check.invalid" {
			return ProbeConfirmed, "preflight for an outside origin still accepted"
		}
	}
	return ProbeNotReproduced, ""
}

// probeTrace sends one TRACE and records only a boolean and the status: the
// echoed bytes (which could reflect anything a client sends) are never kept.
func probeTrace(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	path := "/"
	if len(r.opts.Inputs.Paths) > 0 {
		path = r.opts.Inputs.Paths[0]
	}
	x := r.try(ctx, req{Method: "TRACE", URL: r.abs(path).String()})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	echoed := x.Status == 200 && strings.Contains(string(x.Body), "TRACE /")
	if echoed {
		return ProbeConfirmed, fmt.Sprintf("TRACE answered %d and echoed the request line (echo bytes not recorded)", x.Status)
	}
	return ProbeNotReproduced, ""
}

// probeRedirect tries the next fixed open-redirect value on the named
// endpoint. The destination is always the fixed classload-check.invalid.
func probeRedirect(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	if len(r.opts.Inputs.RedirectURLs) == 0 {
		return ProbeInconclusive, "needs --redirect-url"
	}
	key := r.opts.Inputs.RedirectKey
	if key == "" {
		key = "next"
	}
	u := *r.abs(r.opts.Inputs.RedirectURLs[0])
	q := u.Query()
	q.Set(key, "//classload-check.invalid")
	u.RawQuery = q.Encode()
	x := r.try(ctx, req{Method: "GET", URL: u.String()})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	if loc := x.Header.Get("Location"); strings.Contains(loc, "classload-check.invalid") {
		return ProbeConfirmed, "Location points at the fixed test host again"
	}
	return ProbeNotReproduced, ""
}

// probeLoginEmpty posts an empty form to the owner-named login URL. It only
// verifies auth.enum.response: a real login endpoint processes the form
// instead of answering 404/405.
func probeLoginEmpty(ctx context.Context, r *run, f *Finding) (Verdict, string) {
	if r.opts.Inputs.LoginURL == "" {
		return ProbeInconclusive, "needs --login-url"
	}
	x := r.try(ctx, req{Method: "POST", URL: r.abs(r.opts.Inputs.LoginURL).String(),
		Header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, Body: []byte("")})
	if x == nil || x.Err != nil {
		return ProbeInconclusive, "probe request failed"
	}
	if x.Status == 404 || x.Status == 405 {
		return ProbeNotReproduced, ""
	}
	return ProbeConfirmed, fmt.Sprintf("the login endpoint processed an empty form: HTTP %d", x.Status)
}
