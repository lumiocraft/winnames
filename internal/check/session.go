package check

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
)

// Session is one run split into steps, so a planner (the rule-based one or the
// AI one) can decide the order and subset of checks. Every step uses the same
// run: the same gate, the same single budget, the same pinned address. A
// planner can only name check IDs from Pending(); it cannot send anything.
type Session struct {
	r       *run
	res     *Result
	defs    []Def
	done    map[string]bool
	probed  map[string]bool // "probeID|findingID" pairs already run (R3: once per run)
	blocked string
	cancel  context.CancelFunc
	ctx     context.Context
}

// NewSession validates the options (gate, level, budget), fetches the base
// pages once and returns a session. Nothing else is sent until RunIDs.
func (e Engine) NewSession(ctx context.Context, opts Options) (*Session, error) {
	o, u, err := e.normalise(opts)
	if err != nil {
		return nil, err
	}
	defs, skipped := selection(o, u)
	ctx, cancel := context.WithTimeout(ctx, o.Budget.MaxDuration)
	o.Budget.MaxRequests = budgetFor(o, defs)
	r := newRun(o, u)
	s := &Session{r: r, defs: defs, done: map[string]bool{}, probed: map[string]bool{}, cancel: cancel, ctx: ctx,
		res: &Result{Started: time.Now(), Target: o.Decision.Host, Level: o.MaxLevel, Skipped: skipped, Findings: []Finding{}, Passed: []string{}}}
	if len(defs) > 0 {
		pgs, err := r.pages(ctx)
		if err != nil {
			cancel()
			return nil, err
		}
		if len(pgs) > 0 && pgs[0].R.Err != nil {
			var cv *tls.CertificateVerificationError
			if !errors.As(pgs[0].R.Err, &cv) {
				cancel()
				return nil, fmt.Errorf("%w: %s", ErrUnreachable, safety.RedactText(pgs[0].R.Err.Error()))
			}
			s.blocked = "HTTP probes skipped: the certificate is not trusted (private CA? use --ca-file)"
			s.res.Warnings = append(s.res.Warnings, s.blocked)
		}
	}
	return s, nil
}

// Close releases the session timer.
func (s *Session) Close() { s.cancel() }

// Pending lists the IDs of selected checks that have not run, in catalogue order.
func (s *Session) Pending() []string {
	var o []string
	for _, d := range s.defs {
		if !s.done[d.ID] {
			o = append(o, d.ID)
		}
	}
	return o
}

// PendingDefs is Pending with the catalogue entries.
func (s *Session) PendingDefs() []Def {
	var o []Def
	for _, d := range s.defs {
		if !s.done[d.ID] {
			o = append(o, d)
		}
	}
	return o
}

// BudgetLeft is the number of requests the session may still send.
func (s *Session) BudgetLeft() int {
	n, _ := s.r.counts()
	return max(0, s.r.maxReq-n)
}

// Result is the live result so far (not sorted, not finished).
func (s *Session) Result() *Result { return s.res }

// Facts returns a few enum facts about what the base pages showed, for planners.
// Only fixed words, never target text.
func (s *Session) Facts() map[string]string {
	f := map[string]string{"scheme": s.r.base.Scheme, "html": "no", "cookies_seen": "no", "login_configured": "no", "api_configured": "no"}
	pgs, _ := s.r.pages(s.ctx)
	for _, p := range pgs {
		if p.R.Err != nil {
			continue
		}
		if isHTML(p.R) {
			f["html"] = "yes"
		}
		if p.R.Header.Get("Set-Cookie") != "" {
			f["cookies_seen"] = "yes"
		}
		if p.R.Header.Get("Access-Control-Allow-Origin") != "" {
			f["cors_headers_seen"] = "yes"
		}
	}
	in := s.r.opts.Inputs
	if in.LoginURL != "" {
		f["login_configured"] = "yes"
	}
	if in.APIPath != "" {
		f["api_configured"] = "yes"
	}
	return f
}

// RunIDs runs the named checks that are pending and selected, in the order
// given. Unknown, already-run or unselected IDs are ignored. It returns the IDs it ran.
func (s *Session) RunIDs(ctx context.Context, ids []string) []string {
	byID := map[string]Def{}
	for _, d := range s.defs {
		byID[d.ID] = d
	}
	var ran []string
	for _, id := range ids {
		d, ok := byID[id]
		if !ok || s.done[id] {
			continue
		}
		s.done[id] = true
		ran = append(ran, id)
		res := s.res
		if s.blocked != "" && !strings.HasPrefix(d.ID, "tls.") {
			res.Skipped = append(res.Skipped, Skipped{d.ID, s.blocked})
			continue
		}
		if err := ctx.Err(); err != nil {
			res.Skipped = append(res.Skipped, Skipped{d.ID, "run stopped: " + err.Error()})
			continue
		}
		if err := s.ctx.Err(); err != nil {
			res.Skipped = append(res.Skipped, Skipped{d.ID, "run stopped: " + err.Error()})
			continue
		}
		fn := impls[d.ID]
		if fn == nil {
			res.Skipped = append(res.Skipped, Skipped{d.ID, "not implemented"})
			continue
		}
		f, why := fn(s.ctx, s.r, d)
		switch {
		case errors.Is(s.r.lastErr, ErrBudget):
			res.Skipped = append(res.Skipped, Skipped{d.ID, "budget used up"})
			s.r.lastErr = nil
		case why != "":
			res.Skipped = append(res.Skipped, Skipped{d.ID, why})
		case f != nil:
			res.Findings = append(res.Findings, *f)
		default:
			res.Passed = append(res.Passed, d.ID)
		}
	}
	return ran
}

// Finish totals the counters and sorts the findings by severity.
func (s *Session) Finish() *Result {
	res := s.res
	res.Ended = time.Now()
	res.Requests, res.BytesSent = s.r.counts()
	sort.SliceStable(res.Findings, func(i, j int) bool { return res.Findings[i].Severity.Rank() > res.Findings[j].Severity.Rank() })
	return res
}
