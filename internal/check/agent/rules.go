// Package agent is the assist loop of classload check. It decides the ORDER in
// which catalogue checks run and writes short explanations. It cannot send a
// request, name a URL, add a check or change a severity: it only returns check
// IDs from the session's pending list, and all traffic still goes through the
// check engine's single gate and budget. The rule-based planner and explainer
// here need no key and are also the fallback for the AI versions.
package agent

import (
	"sort"
	"strings"

	"github.com/lumiocraft/classload/internal/check"
)

// followUps: when a finding with this ID exists, these checks (IDs or ID prefixes) move up.
var followUps = map[string][]string{
	"cors.reflect.credentials": {"cors."},
	"cors.null.origin":         {"cors."},
	"cors.origin.match.loose":  {"cors."},
	"err.stacktrace":           {"exp.", "err."},
	"err.sql.text":             {"exp.", "err."},
	"exp.files.well-known":     {"exp.", "hdr.banner"},
	"cookie.secure.missing":    {"cookie.", "hdr.hsts"},
	"cookie.httponly.missing":  {"cookie.", "hdr.csp"},
	"hdr.csp.missing":          {"hdr.csp", "cookie.httponly"},
	"tls.version.legacy":       {"tls."},
	"tls.cipher.weak":          {"tls."},
	"auth.ratelimit.none":      {"auth."},
	"auth.lockout.none":        {"auth."},
}

// Done describes a finished check for planners: only the ID and the outcome.
type Done struct {
	ID      string
	Finding bool
}

// RulePlan orders the pending checks: follow-ups of findings first, then by
// severity, then cheaper first, then catalogue order. It is deterministic.
func RulePlan(pending []check.Def, findings []check.Finding) []string {
	boost := map[string]int{}
	for _, f := range findings {
		for _, p := range followUps[f.ID] {
			for _, d := range pending {
				if d.ID == p || strings.HasPrefix(d.ID, p) {
					boost[d.ID]++
				}
			}
		}
	}
	idx := map[string]int{}
	for i, d := range pending {
		idx[d.ID] = i
	}
	out := append([]check.Def{}, pending...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if boost[a.ID] != boost[b.ID] {
			return boost[a.ID] > boost[b.ID]
		}
		if a.Severity.Rank() != b.Severity.Rank() {
			return a.Severity.Rank() > b.Severity.Rank()
		}
		if a.Requests != b.Requests {
			return a.Requests < b.Requests
		}
		return idx[a.ID] < idx[b.ID]
	})
	ids := make([]string, len(out))
	for i, d := range out {
		ids[i] = d.ID
	}
	return ids
}

// why: one sentence per category, fixed text.
var why = map[check.Category]string{
	check.CatHeaders:    "Browsers use these headers to switch on protections; without them an injection or a framing attack has more room.",
	check.CatCookies:    "Cookie flags decide whether scripts, other sites or plain-text connections can read or send the session.",
	check.CatTLS:        "Weak or misconfigured TLS lets an on-path attacker read or change traffic, or makes visitors see warnings.",
	check.CatCORS:       "A loose CORS policy lets another website read responses made with the visitor's login.",
	check.CatErrors:     "Error pages that show internals tell an attacker which software and paths to target.",
	check.CatExposure:   "Files and methods that should not be public can leak secrets or give a foothold.",
	check.CatRedirect:   "An open redirect makes phishing links look like they come from your domain.",
	check.CatAuth:       "Without throttling, an attacker can try passwords or abuse an endpoint at machine speed.",
	check.CatResilience: "Missing size and time limits let one client tie up the server.",
}

// whyByID overrides the category sentence for findings it does not fit: the
// header category text is about browser protections and framing.
var whyByID = map[string]string{
	"hdr.ratelimit.missing": "Without rate-limit headers, well-behaved clients cannot tell how fast they may go or when to back off. This does not show whether throttling exists.",
	"hdr.banner.version":    "A version banner tells an attacker which known flaws to try.",
	"hdr.cache.sensitive":   "A shared cache or a later user of the same browser could be served a page meant for one person.",
}

// RuleExplain writes a short note for each finding from the catalogue and a
// few combined-risk sentences. Plain text only, fixed templates.
func RuleExplain(findings []check.Finding) (map[string]string, []string) {
	notes := map[string]string{}
	have := map[string]bool{}
	for _, f := range findings {
		have[f.ID] = true
		w := why[f.Category]
		if o, ok := whyByID[f.ID]; ok {
			w = o
		}
		if w != "" {
			notes[f.ID] = w
		}
	}
	any := func(ids ...string) bool {
		for _, id := range ids {
			if have[id] {
				return true
			}
		}
		return false
	}
	var chains []string
	add := func(c bool, s string) {
		if c && len(chains) < check.MaxChains {
			chains = append(chains, s)
		}
	}
	add(any("hdr.csp.missing", "hdr.csp.unsafe") && have["cookie.httponly.missing"],
		"No effective CSP and a session cookie readable by scripts: one injected script could take over a session.")
	add(have["cors.reflect.credentials"] && have["cookie.samesite.missing"],
		"Any site can read authenticated responses through the reflected CORS policy, and the cookie has no SameSite limit.")
	add(any("err.stacktrace", "err.sql.text") && any("exp.files.well-known", "hdr.banner.version"),
		"Error pages and exposed files together give an attacker the software, versions and paths to aim at.")
	add(any("tls.version.legacy", "tls.cipher.weak") && any("hdr.hsts.missing", "hdr.hsts.weak"),
		"Legacy TLS without a strong HSTS policy makes downgrade attacks easier.")
	add(have["auth.lockout.none"] && have["auth.ratelimit.none"],
		"No lockout and no rate limit: passwords can be guessed at full speed.")
	add(have["redir.open"] && any("cookie.secure.missing", "cookie.samesite.missing"),
		"An open redirect plus weak cookie flags makes login phishing and session theft simpler.")
	return notes, chains
}
