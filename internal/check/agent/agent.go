package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/lumiocraft/classload/internal/check"
	"github.com/lumiocraft/classload/internal/check/ai"
)

// Config for Run. A nil Router means rules only (no key needed).
type Config struct {
	Router    *ai.Router
	MaxRounds int // planning rounds with the model, default 3
	PerRound  int // checks run per round, default 8
	// Show receives the exact prompts before they are sent (--ai-show). Optional.
	Show func(system, user string)
	// Warn is called when a model round is rejected and the local rule
	// planner or rule notes take over, so the user sees the fallback. Optional.
	Warn func(string)
	// Agent enables the bounded verification loop after the normal pass.
	Agent      bool
	AgentSteps int // verification rounds, default 3, hard cap AgentMaxSteps
}

// Sent is the report line that says what left the machine.
const SentAI = "check ids, severities and fixed enum facts only; no URLs, hosts, headers, bodies, cookies or evidence"
const SentNone = "nothing: rules only"

// Run is the assist loop: round 0 runs the passive base, later rounds run
// what the planner picks, a final pass runs anything left (coverage is the
// same as a plain run, only the order differs), then notes and chains are added.
func Run(ctx context.Context, eng check.Engine, opts check.Options, cfg Config) (*check.Result, error) {
	if cfg.MaxRounds <= 0 {
		cfg.MaxRounds = 3
	}
	if cfg.PerRound <= 0 {
		cfg.PerRound = 8
	}
	s, err := eng.NewSession(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	as := &check.Assist{Mode: "rules", Sent: SentNone}
	if cfg.Router != nil {
		as.Mode, as.Sent = "ai", SentAI
	}
	used := map[string]bool{}

	// Round 0: passive L0 base, no planning needed.
	var base []string
	for _, d := range s.PendingDefs() {
		if d.Level == check.L0 {
			base = append(base, d.ID)
		}
	}
	s.RunIDs(ctx, base)

	for round := 0; round < cfg.MaxRounds && len(s.Pending()) > 0; round++ {
		pending := s.PendingDefs()
		rule := RulePlan(pending, s.Result().Findings)
		pick := rule
		if cfg.Router != nil {
			if p, ok := askPlan(ctx, cfg, s, pending, as, used); ok {
				pick = p.Order
				as.PlanWhy = p.Why
			} else {
				as.Fallbacks++
				warn(cfg, "AI planning round rejected or unavailable; the local rule planner ran this round instead")
			}
		}
		pick = fitBudget(pick, pending, s.BudgetLeft(), cfg.PerRound)
		if len(pick) == 0 {
			break
		}
		s.RunIDs(ctx, pick)
	}
	// Anything still pending runs in rule order: --ai never lowers coverage.
	if rest := s.Pending(); len(rest) > 0 {
		s.RunIDs(ctx, RulePlan(s.PendingDefs(), s.Result().Findings))
	}
	if cfg.Agent {
		runAgentLoop(ctx, cfg, s, as, used)
	}
	res := s.Finish()
	notes, chains := RuleExplain(res.Findings)
	aiNotes := map[string]string{}
	if cfg.Router != nil && len(res.Findings) > 0 {
		if n, c, ok := askExplain(ctx, cfg, res.Findings, as, used); ok {
			aiNotes = n
			if len(c) > 0 {
				chains = c
			}
		} else {
			as.Fallbacks++
			warn(cfg, "AI explanation rejected or unavailable; the report uses the local rule notes")
		}
	}
	for i := range res.Findings {
		id := res.Findings[i].ID
		if n := aiNotes[id]; n != "" {
			res.Findings[i].Note, res.Findings[i].NoteBy = n, "ai"
		} else if n := notes[id]; n != "" {
			res.Findings[i].Note, res.Findings[i].NoteBy = n, "rules"
		}
	}
	if len(chains) > check.MaxChains {
		chains = chains[:check.MaxChains]
	}
	res.Chains = chains
	for p := range used {
		as.Providers = append(as.Providers, p)
	}
	res.Assist = as
	return res, nil
}

// fitBudget keeps picks that are pending, fit the remaining request budget
// (by the catalogue bound) and number at most per. Order is kept.
func fitBudget(pick []string, pending []check.Def, left, per int) []string {
	cost := map[string]int{}
	for _, d := range pending {
		cost[d.ID] = d.Requests
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range pick {
		c, ok := cost[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		if c > left {
			continue
		}
		left -= c
		out = append(out, id)
		if len(out) >= per {
			break
		}
	}
	return out
}

func planData(s *check.Session, pending []check.Def) []string {
	var l []string
	for _, d := range pending {
		l = append(l, fmt.Sprintf("%s: level=%s sev=%s cost=%d", d.ID, strings.ToLower(d.Level.String()), d.Severity, d.Requests))
	}
	for _, f := range s.Result().Findings {
		l = append(l, fmt.Sprintf("done.%s: finding %s", f.ID, f.Confidence))
	}
	for _, id := range s.Result().Passed {
		l = append(l, fmt.Sprintf("done.%s: clean", id))
	}
	for k, v := range s.Facts() {
		l = append(l, fmt.Sprintf("fact.%s: %s", k, v))
	}
	l = append(l, fmt.Sprintf("budget: left=%d", s.BudgetLeft()))
	return l
}

func warn(cfg Config, msg string) {
	if cfg.Warn != nil {
		cfg.Warn(msg)
	}
}

func askPlan(ctx context.Context, cfg Config, s *check.Session, pending []check.Def, as *check.Assist, used map[string]bool) (ai.Plan, bool) {
	user := "Order these pending checks, most useful first, for the findings so far.\n" + ai.Datum(planData(s, pending))
	if cfg.Show != nil {
		cfg.Show(ai.SystemPlan, user)
	}
	resp, err := cfg.Router.Complete(ctx, ai.Request{System: ai.SystemPlan, User: user, MaxTokens: 400})
	as.Calls++
	if err != nil {
		return ai.Plan{}, false
	}
	// allowed is the post-selection pending set: checks dropped by level,
	// --only or --skip are not in it, so the model can never re-add one.
	ids := make([]string, len(pending))
	for i, d := range pending {
		ids[i] = d.ID
	}
	p, err := ai.ValidatePlan(resp.Text, ids)
	if err != nil {
		return ai.Plan{}, false
	}
	used[resp.Provider] = true
	return p, true
}

func askExplain(ctx context.Context, cfg Config, fs []check.Finding, as *check.Assist, used map[string]bool) (map[string]string, []string, bool) {
	var lines []string
	var ids []string
	for _, f := range fs {
		lines = append(lines, fmt.Sprintf("%s: sev=%s conf=%s", f.ID, f.Severity, f.Confidence))
		ids = append(ids, f.ID)
	}
	user := "Explain these findings for the site owner.\n" + ai.Datum(lines)
	if cfg.Show != nil {
		cfg.Show(ai.SystemExplain, user)
	}
	resp, err := cfg.Router.Complete(ctx, ai.Request{System: ai.SystemExplain, User: user, MaxTokens: 900})
	as.Calls++
	if err != nil {
		return nil, nil, false
	}
	e, err := ai.ValidateExplain(resp.Text, ids)
	if err != nil {
		return nil, nil, false
	}
	used[resp.Provider] = true
	return e.Notes, e.Chains, true
}
