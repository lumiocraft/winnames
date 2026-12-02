package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/lumiocraft/classload/internal/check"
	"github.com/lumiocraft/classload/internal/check/ai"
)

// The agent verification loop (`check --agent`). After the normal pass and
// the notes pass, a planner picks verification probes from the fixed menu
// (check.Probes) for the findings the pass produced, and the session runs
// them through the same gated send path. The model only ever names probe IDs
// and finding IDs from datum lines; it never sees a response and never
// judges one. Offline (no router) the rule planner picks in severity order.
// Bounds: at most AgentMaxSteps rounds, MaxProbesPerRound picks per round,
// AgentMaxProbes probes per run, and a round starts only when its worst-case
// cost fits the budget left.

const (
	AgentMaxSteps  = 5
	AgentMaxProbes = 32
)

// verifiable lists findings that still have a verdict pending and at least
// one applicable probe.
func verifiable(res *check.Result) []string {
	var out []string
	for _, f := range res.Findings {
		if f.Verified == "" && len(check.ProbesFor(f.ID)) > 0 {
			out = append(out, f.ID)
		}
	}
	return out
}

// rulePickProbes is the offline planner: the first applicable probe for each
// finding, in the report's severity order.
func rulePickProbes(findings []string, picked map[string]bool) []ai.ProbePick {
	var out []ai.ProbePick
	for _, fid := range findings {
		for _, pid := range check.ProbesFor(fid) {
			if !picked[pid+"|"+fid] {
				out = append(out, ai.ProbePick{ID: pid, For: fid})
				break
			}
		}
		if len(out) >= ai.MaxProbesPerRound {
			break
		}
	}
	return out
}

// probeData builds the datum lines the planner sees: finding enums, the probe
// menu for each, prior rounds as fixed verdict words. Never evidence text.
func probeData(findings []string, res *check.Result, history []string, budgetLeft int) []string {
	sev := map[string]string{}
	conf := map[string]string{}
	for _, f := range res.Findings {
		sev[f.ID], conf[f.ID] = string(f.Severity), string(f.Confidence)
	}
	var l []string
	for _, fid := range findings {
		l = append(l, fmt.Sprintf("%s: sev=%s conf=%s probes=%s", fid, sev[fid], conf[fid], strings.Join(check.ProbesFor(fid), ",")))
	}
	l = append(l, history...)
	l = append(l, fmt.Sprintf("budget: left=%d", budgetLeft))
	return l
}

// askProbePlan runs one planning round through the router.
func askProbePlan(ctx context.Context, cfg Config, findings []string, res *check.Result, history []string, budgetLeft int, as *check.Assist, used map[string]bool) ([]ai.ProbePick, string, bool) {
	user := "Pick verification probes for these findings.\n" + ai.Datum(probeData(findings, res, history, budgetLeft))
	if cfg.Show != nil {
		cfg.Show(ai.SystemAgentPlan, user)
	}
	resp, err := cfg.Router.Complete(ctx, ai.Request{System: ai.SystemAgentPlan, User: user, MaxTokens: 500})
	as.Calls++
	if err != nil {
		return nil, "", false
	}
	p, err := ai.ValidateProbePlan(resp.Text, findings, check.ProbesFor)
	if err != nil {
		return nil, "", false
	}
	used[resp.Provider] = true
	return p.Probes, p.Why, true
}

// runAgentLoop executes the bounded verification loop on the finished pass.
func runAgentLoop(ctx context.Context, cfg Config, s *check.Session, as *check.Assist, used map[string]bool) {
	steps := cfg.AgentSteps
	if steps <= 0 {
		steps = 3
	}
	if steps > AgentMaxSteps {
		steps = AgentMaxSteps
	}
	picked := map[string]bool{}
	probesRun := 0
	var history []string
	for step := 0; step < steps; step++ {
		cands := verifiable(s.Result())
		if len(cands) == 0 || probesRun >= AgentMaxProbes {
			break
		}
		picks := rulePickProbes(cands, picked)
		if cfg.Router != nil {
			if p, why, ok := askProbePlan(ctx, cfg, cands, s.Result(), history, s.BudgetLeft(), as, used); ok {
				picks = p
				as.PlanWhy = why
			} else {
				as.Fallbacks++
				warn(cfg, "AI probe-planning round rejected or unavailable; the local rule planner ran this round instead")
			}
		}
		// Budget gate: a round starts only with its worst-case cost covered;
		// trim the tail until it fits (R7).
		wanted := len(picks)
		for len(picks) > 0 && probeCost(picks) > s.BudgetLeft() {
			picks = picks[:len(picks)-1]
		}
		if len(picks) == 0 {
			if wanted > 0 && probesRun == 0 {
				warn(cfg, "agent verification skipped: request budget used up")
			}
			break
		}
		ran := 0
		for _, pk := range picks {
			if probesRun >= AgentMaxProbes {
				break
			}
			key := pk.ID + "|" + pk.For
			if picked[key] {
				continue
			}
			picked[key] = true
			v, did, _ := s.RunProbe(ctx, pk.ID, pk.For)
			if !did {
				continue
			}
			probesRun++
			ran++
			history = append(history, fmt.Sprintf("round%d.%s.%s: %s", step+1, pk.ID, pk.For, v))
		}
		as.Steps = step + 1
		if ran == 0 {
			break
		}
	}
	as.Probes = probesRun
}

func probeCost(picks []ai.ProbePick) int {
	n := 0
	for _, pk := range picks {
		if p := check.ProbeByID(pk.ID); p != nil {
			n += p.Requests
		}
	}
	return n
}
