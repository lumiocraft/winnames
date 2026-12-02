// Package check is the "check" module: deterministic security and resilience
// checks against a target the user OWNS. It is not a pentest tool. No exploit
// payloads, no injection strings, no brute force lists, no third-party traffic.
// Every request goes through the same gate as a load run:
//
//	safety.Check (ownership + allowlist + blocklist + caps)  ->  check.Plan  ->  run
//
// See docs/check.md for the full design and the exclusions.
package check

import (
	"context"
	"crypto/x509"
	"errors"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// ErrNotImplemented marks a check whose runner is not written yet.
var ErrNotImplemented = errors.New("not implemented")

// Severity of a finding, from the impact if the weakness is real.
type Severity string

const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
	Info     Severity = "info"
)

// Rank orders severities for --fail-on (Critical highest).
func (s Severity) Rank() int {
	switch s {
	case Critical:
		return 4
	case High:
		return 3
	case Medium:
		return 2
	case Low:
		return 1
	}
	return 0
}

// Level is how intrusive a check is. A run states the highest level it may use.
//
//	L0 passive: reads responses to 1 to 5 ordinary GET/HEAD requests, plus one TLS handshake per protocol version.
//	L1 light active: a fixed, small number of extra probes (OPTIONS, TRACE, one bad request, a fixed list of well-known paths, CORS Origin variants). Each check has a fixed request bound in the catalog.
//	L2 resilience: sends load or holds slow connections. Needs --resilience, a second typed confirmation, and runs inside the load caps.
type Level int

const (
	L0 Level = iota
	L1
	L2
)

// Confidence says how sure the check is that the finding is real.
type Confidence string

const (
	Certain Confidence = "certain" // the response itself proves it
	Likely  Confidence = "likely"  // strongly suggests it, one more fact needed
	Hint    Confidence = "hint"    // worth a human look
)

// Category groups checks in the report.
type Category string

const (
	CatHeaders    Category = "headers"
	CatCookies    Category = "cookies"
	CatTLS        Category = "tls"
	CatCORS       Category = "cors"
	CatErrors     Category = "error-leakage"
	CatExposure   Category = "exposure"
	CatAuth       Category = "auth-abuse"
	CatRedirect   Category = "redirects"
	CatResilience Category = "resilience"
)

// Def is the static description of one check: what it looks at, how bad it is,
// how to fix it. It is data, so docs, reports and tests share one catalogue.
type Def struct {
	ID         string // stable, e.g. "hdr.hsts.missing"
	Category   Category
	Title      string
	Severity   Severity
	Level      Level
	Requests   int    // upper bound of requests (or connections) the check may open
	NeedsInput string // config the user must give, e.g. "login endpoint + test account"; empty if none
	What       string // what is observed, in one sentence
	Fix        string // fix advice for the owner
	Ref        string // https reference (OWASP, MDN, RFC)
	CWE        string // optional, e.g. "CWE-693"
	Safety     string // why this check is safe on an owned target, for the safety critic
}

// Finding is one result. Evidence is already redacted (safety/redact) and truncated.
type Finding struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Category   Category   `json:"category"`
	Severity   Severity   `json:"severity"`
	Confidence Confidence `json:"confidence"`
	URL        string     `json:"url,omitempty"`
	Evidence   string     `json:"evidence,omitempty"` // for example the header line seen, max 512 bytes
	Fix        string     `json:"fix"`
	Ref        string     `json:"ref,omitempty"`
	CWE        string     `json:"cwe,omitempty"`
	Note       string     `json:"note,omitempty"`    // explanation added by the assist layer; never replaces Fix or Severity
	NoteBy     string     `json:"note_by,omitempty"` // "rules" or "ai"
	// Verified is set by the agent probe loop: "confirmed" (a probe reproduced
	// the condition; confidence was raised to Certain) or "not-reproduced" (a
	// probe contradicts it; confidence and severity are never lowered).
	Verified string `json:"verified,omitempty"`
}

// Result of a check run. Passed lists checks that ran and found nothing, so a
// report can say what was verified and not only what failed.
type Result struct {
	Started   time.Time `json:"started"`
	Ended     time.Time `json:"ended"`
	Target    string    `json:"target"`
	Level     Level     `json:"level"`
	Findings  []Finding `json:"findings"`
	Passed    []string  `json:"passed"` // Def IDs
	Skipped   []Skipped `json:"skipped"`
	Requests  int       `json:"requests"` // requests and handshakes actually sent
	BytesSent int64     `json:"bytes_sent"`
	Warnings  []string  `json:"warnings,omitempty"`
	Chains    []string  `json:"chains,omitempty"` // at most MaxChains short combined-risk sentences from the assist layer
	Assist    *Assist   `json:"assist,omitempty"`
}

// MaxChains caps the chain sentences in a report.
const MaxChains = 5

// Assist records how the assist layer was used, so a report is honest about it.
type Assist struct {
	Mode      string   `json:"mode"`                // "rules" or "ai"
	Providers []string `json:"providers,omitempty"` // providers that answered
	Calls     int      `json:"calls"`               // model calls made
	Fallbacks int      `json:"fallbacks"`           // rounds where model output was rejected or unavailable and rules were used
	Steps     int      `json:"steps,omitempty"`     // agent verification rounds run
	Probes    int      `json:"probes,omitempty"`    // verification probes run
	Sent      string   `json:"sent"`                // what left the machine
	PlanWhy   string   `json:"plan_why,omitempty"`  // the model's own one-line reason for its order, cleaned and capped by ValidatePlan; never rendered raw
}

// Skipped explains a check that did not run (needs input, level too high, not applicable).
type Skipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// Options for a run.
type Options struct {
	Test      *spec.Test      // target, safety block, vars
	Decision  safety.Decision // from safety.Check; Plan and Run refuse a Decision with Problems
	Safety    safety.Options  // same options the load run uses (allowlist, caps)
	MaxLevel  Level           // highest level allowed
	Only      []string        // check IDs or categories to run; empty means all allowed by MaxLevel
	Skip      []string
	Inputs    Inputs
	FailOn    Severity // exit code 1 when a finding at or above this exists; default high
	Budget    Budget
	Resilient ResilienceConfig // used only when MaxLevel == L2
	// ResilienceConfirm is the typed second confirmation for L2: it must
	// equal the target host name, so enabling load is never one flag away.
	ResilienceConfirm string
	RootCAs           *x509.CertPool // optional private CA of the owner; nil means the system roots
}

// Inputs is the extra configuration some checks need. Nothing is guessed.
type Inputs struct {
	Paths        []string // pages to fetch for headers/cookies; default "/"
	LoginURL     string   // for the lockout check, owned test account only
	LoginForm    map[string]string
	TestUser     string
	RedirectURLs []string // endpoints with a redirect parameter, e.g. /go?next=
	RedirectKey  string   // parameter name to probe (default "next")
	HTTPURL      string   // plain-http base of the same site, for the http-to-https redirect check
	APIPath      string   // endpoint for rate-limit and overload checks
}

// Budget is a hard ceiling for one run, enforced by the runner on top of safety caps.
type Budget struct {
	MaxRequests    int           // default: sum of the selected checks' request bounds plus 6 (printed by --dry-run); hard ceiling 500
	MaxConns       int           // default 50, hard limit 200 (L2)
	MaxBytesSent   int64         // request bytes sent per run, default 16 MiB
	MaxDuration    time.Duration // default 2m, hard limit 10m
	MaxBytesPerReq int           // response bytes read per request, default 64 KiB
}

// ResilienceConfig is the L2 section. Every number is capped by safety.Caps too.
type ResilienceConfig struct {
	SlowConns      int           // concurrent slow connections, default 30
	SlowHold       time.Duration // how long each is held open, default 20s
	OverloadMaxRPS float64       // peak of the overload ramp, default 200 and never above safety MaxRPS
	OverloadStep   time.Duration // time per ramp step, default 10s
	RecoveryWindow time.Duration // how long to watch recovery after load stops, default 30s
}

// Plan is what a run would do, printed by --dry-run before a single packet is sent.
type Plan struct {
	Target      string
	Level       Level
	Checks      []Def
	Skipped     []Skipped
	MaxRequests int
	MaxConns    int
	Warnings    []string
}

// Runner is implemented by the check engine (one Runner for all checks).
type Runner interface {
	// Plan lists the checks that would run and the request budget. It sends nothing.
	Plan(opts Options) (Plan, error)
	// Run executes the plan. It refuses when opts.Decision has problems, never
	// follows a redirect to a host that safety.AllowedRequestHost rejects, and
	// stops at the budget.
	Run(ctx context.Context, opts Options) (*Result, error)
}

// Exit code 6 is used when a finding at or above FailOn exists (0 clean, 4 refused by safety, as in docs/ARCHITECTURE.md).
const ExitFindings = 6

// String returns L0, L1 or L2.
func (l Level) String() string { return [...]string{"L0", "L1", "L2"}[max(0, min(int(l), 2))] }

// ParseLevel reads "L0", "L1", "L2" (any case) or "0", "1", "2".
func ParseLevel(s string) (Level, bool) {
	switch strings.ToUpper(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(s)), "L")) {
	case "0":
		return L0, true
	case "1":
		return L1, true
	case "2":
		return L2, true
	}
	return L0, false
}
