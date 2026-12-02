package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/lumiocraft/classload/internal/check"
	"github.com/lumiocraft/classload/internal/check/agent"
	"github.com/lumiocraft/classload/internal/check/ai"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// exitFindings is returned when a finding at or above --fail-on exists.
const exitFindings = check.ExitFindings

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `usage: classload check <url> [flags]

Security and resilience checks for a site you own. Read-mostly: no payloads, no
exploits, no password lists, no other hosts. Local targets need nothing extra;
any other target needs --i-own-this, --yes <host:port> and --allow <host>.
Use --dry-run to see every request before anything is sent.

Exit codes: 0 clean, 1 aborted or unreachable, 2 usage, 3 a needed check is not implemented in this build,
4 refused by safety, 5 internal, 6 findings at or above --fail-on.

`)
		fs.PrintDefaults()
	}
	var sf safetyFlags
	sf.register(fs)
	var paths, loginFields, redirects, only, skip listFlag
	level := fs.String("level", "L1", "highest level to run: L0 passive, L1 light active, L2 resilience (L2 also needs --resilience and --resilience-confirm)")
	failOn := fs.String("fail-on", "high", "exit 6 when a finding at or above this severity exists: info, low, medium, high, critical")
	dry := fs.Bool("dry-run", false, "print the checks and the request budget, send nothing")
	iOwn := fs.Bool("i-own-this", false, "state that you own the target (required for non-local targets)")
	fs.Var(&paths, "path", "page to fetch for header and cookie checks, repeatable, at most 5 (default /)")
	apiPath := fs.String("api-path", "", "API endpoint for CORS, rate-limit and body-size checks (default / for CORS)")
	loginURL := fs.String("login-url", "", "login endpoint, for the lock-out and user-enumeration checks")
	fs.Var(&loginFields, "login-field", "login form field key=value, repeatable; use {user} and {password} as placeholders")
	testUser := fs.String("test-user", "", "test account you created for this check (only wrong passwords are ever sent)")
	fs.Var(&redirects, "redirect-url", "endpoint with a redirect parameter, repeatable")
	redirKey := fs.String("redirect-key", "next", "name of the redirect parameter")
	httpURL := fs.String("http-url", "", "plain-http address of the same site, for the http-to-https redirect check")
	caFile := fs.String("ca-file", "", "PEM file with your private CA, to trust it for this run")
	maxReq := fs.Int("max-requests", 0, "request budget (default: the sum of the selected checks' bounds, hard limit 500)")
	fs.Var(&only, "only", "run only these check IDs, ID prefixes or categories, repeatable")
	fs.Var(&skip, "skip", "skip these check IDs, ID prefixes or categories, repeatable")
	formats := fs.String("format", "", "report formats, comma separated: json, html, junit, sarif")
	out := fs.String("out", "", "directory for the report files (default ./classload-check-report when --format is set)")
	quiet := fs.Bool("quiet", false, "print only the summary line")
	aiFlag := fs.Bool("ai", false, "let a free AI provider order the checks and explain findings (BYOK: key from GEMINI_API_KEY, GROQ_API_KEY or OPENROUTER_API_KEY; coverage never changes)")
	smart := fs.Bool("smart", false, "reorder checks and add notes with the local rule engine; no key needed, nothing leaves the machine")
	var aiModels listFlag
	fs.Var(&aiModels, "ai-model", "model for an AI provider as provider=name (gemini, groq, openrouter), repeatable; or env CLASSLOAD_AI_MODEL_<PROVIDER>; openrouter needs a :free model")
	aiShow := fs.Bool("ai-show", false, "print the exact prompts to stderr before they are sent")
	agentF := fs.Bool("agent", false, "after the checks, run a bounded verification loop: probes from a fixed menu confirm or contradict findings (with --ai a model picks them, otherwise rules)")
	agentSteps := fs.Int("ai-agent-steps", 3, "agent verification rounds (1-5)")
	resil := fs.Bool("resilience", false, "enable L2 resilience checks: hold slow connections and open many connections (needs --resilience-confirm)")
	resConfirm := fs.String("resilience-confirm", "", "typed confirmation for L2: must equal the target host name")
	resConns := fs.Int("res-conns", 0, "connections each L2 check uses (default 30, hard limit 100)")
	resHold := fs.Duration("res-hold", 0, "how long an L2 slow connection is held (default 20s, hard limit 60s)")
	target, rest := splitFile(args)
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	if target == "" {
		fmt.Fprint(stderr, "classload check: a target URL is required\n\n")
		fs.Usage()
		return exitUsage
	}
	lv, ok := check.ParseLevel(*level)
	if !ok {
		fmt.Fprintf(stderr, "classload check: bad --level %q (L0, L1, L2)\n", *level)
		return exitUsage
	}
	if *resil {
		lv = check.L2
	} else if lv == check.L2 {
		fmt.Fprintln(stderr, "classload check: level L2 needs --resilience and --resilience-confirm <host>")
		return exitUsage
	}
	sev := check.Severity(strings.ToLower(*failOn))
	switch sev {
	case check.Info, check.Low, check.Medium, check.High, check.Critical:
	default:
		fmt.Fprintf(stderr, "classload check: bad --fail-on %q\n", *failOn)
		return exitUsage
	}
	var fmts []string
	for _, f := range strings.Split(*formats, ",") {
		if f = strings.TrimSpace(strings.ToLower(f)); f != "" {
			if _, err := check.Write(f, &check.Result{}); err != nil {
				fmt.Fprintln(stderr, "classload check:", err)
				return exitUsage
			}
			fmts = append(fmts, f)
		}
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		fmt.Fprintf(stderr, "classload check: target must be an http or https URL, got %q\n", target)
		return exitUsage
	}
	form := map[string]string{}
	for _, kv := range loginFields {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			fmt.Fprintf(stderr, "classload check: --login-field wants key=value, got %q\n", kv)
			return exitUsage
		}
		form[k] = v
	}
	so, err := sf.options()
	if err != nil {
		fmt.Fprintln(stderr, "classload check:", err)
		return exitUsage
	}
	if *maxReq > 0 {
		so.RaisedCaps = append(so.RaisedCaps, "--max-requests")
	}
	t := &spec.Test{Name: "check " + u.Host, Target: spec.Target{BaseURL: u.Scheme + "://" + u.Host},
		Safety: spec.Safety{IOwnThis: *iOwn, Host: strings.ToLower(sf.yes)}}
	d := safety.Check(t, so)
	if err := d.Err(); err != nil {
		fmt.Fprintln(stderr, "classload check:", err)
		return exitRefused
	}
	var roots *x509.CertPool
	if *caFile != "" {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			fmt.Fprintln(stderr, "classload check:", err)
			return exitUsage
		}
		roots, err = x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(pem) {
			fmt.Fprintln(stderr, "classload check: no certificate found in", *caFile)
			return exitUsage
		}
	}
	// Resolve the page paths against the path part of the URL the user gave.
	base := t.Target.BaseURL
	o := check.Options{Test: t, Decision: d, Safety: so, MaxLevel: lv, Only: only, Skip: skip, FailOn: sev, RootCAs: roots,
		Budget:    check.Budget{MaxRequests: *maxReq},
		Resilient: check.ResilienceConfig{SlowConns: *resConns, SlowHold: *resHold}, ResilienceConfirm: *resConfirm,
		Inputs: check.Inputs{Paths: paths, APIPath: *apiPath, LoginURL: *loginURL, LoginForm: form, TestUser: *testUser,
			RedirectURLs: redirects, RedirectKey: *redirKey, HTTPURL: *httpURL}}
	if len(paths) == 0 && u.Path != "" && u.Path != "/" {
		o.Inputs.Paths = []string{u.RequestURI()}
	}
	_ = base
	for _, w := range d.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	eng := check.Engine{}
	plan, err := eng.Plan(o)
	if err != nil {
		return checkErr(stderr, err)
	}
	if *dry {
		printCheckPlan(stdout, plan, *agentF)
		return exitOK
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var res *check.Result
	if *aiFlag || *smart || *agentF {
		cfg := agent.Config{Warn: func(m string) { fmt.Fprintln(stderr, "classload check:", m) }, Agent: *agentF, AgentSteps: *agentSteps}
		if *aiFlag {
			cfg.Router = buildAIRouter(stderr, aiModels, os.Getenv)
			if cfg.Router == nil {
				fmt.Fprintln(stderr, "classload check: --ai: no usable provider (need a key in GEMINI_API_KEY, GROQ_API_KEY or OPENROUTER_API_KEY plus a model via --ai-model); running in local rules mode")
			}
		}
		if *aiShow {
			if cfg.Router == nil {
				fmt.Fprintln(stderr, "classload check: --ai-show: no provider, no prompts are sent")
			} else {
				cfg.Show = func(system, user string) {
					fmt.Fprintf(stderr, "--- system prompt ---\n%s\n--- prompt ---\n%s\n", system, user)
				}
			}
		}
		res, err = agent.Run(ctx, eng, o, cfg)
	} else {
		res, err = eng.Run(ctx, o)
	}
	if err != nil {
		return checkErr(stderr, err)
	}
	if !*quiet {
		printCheckResult(stdout, res)
	}
	if len(fmts) > 0 {
		dir := *out
		if dir == "" {
			dir = "classload-check-report"
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(stderr, "classload check:", err)
			return exitInternal
		}
		for _, f := range fmts {
			b, err := check.Write(f, res)
			if err == nil {
				p := filepath.Join(dir, "check."+check.Ext(f))
				if err = os.WriteFile(p, b, 0o600); err == nil { // findings describe weaknesses: owner-only, like the recorder HAR
					fmt.Fprintln(stdout, "wrote", p)
				}
			}
			if err != nil {
				fmt.Fprintln(stderr, "classload check:", err)
				return exitInternal
			}
		}
	}
	fmt.Fprintf(stdout, "%d findings, %d passed, %d not run; %d requests sent\n", len(res.Findings), len(res.Passed), len(res.Skipped), res.Requests)
	if res.Worst(sev) {
		return exitFindings
	}
	return exitOK
}

// aiProvider describes one free-tier provider: fixed base URL, key and model
// from the environment, never from the target or the model itself.
type aiProvider struct {
	name, base, keyEnv, modelEnv string
}

var aiProviders = []aiProvider{
	{"gemini", ai.GeminiBase, "GEMINI_API_KEY", "CLASSLOAD_AI_MODEL_GEMINI"},
	{"groq", ai.GroqBase, "GROQ_API_KEY", "CLASSLOAD_AI_MODEL_GROQ"},
	{"openrouter", ai.OpenRouterBase, "OPENROUTER_API_KEY", "CLASSLOAD_AI_MODEL_OPENROUTER"},
}

// buildAIRouter wires every provider that has both a key and a model. A
// provider without a model is skipped with a note rather than guessing one:
// free model names change, so they are configuration, never hardcoded. Keys
// come from the environment only and are never printed. Returns nil when no
// provider is usable.
func buildAIRouter(stderr io.Writer, models []string, getenv func(string) string) *ai.Router {
	chosen := map[string]string{}
	for _, m := range models {
		p, v, ok := strings.Cut(m, "=")
		if !ok || p == "" || v == "" {
			fmt.Fprintf(stderr, "classload check: --ai-model wants provider=name, got %q\n", m)
			continue
		}
		chosen[strings.ToLower(p)] = v
	}
	var ps []ai.Provider
	var keys []string
	for _, spec := range aiProviders {
		key := getenv(spec.keyEnv)
		if key == "" {
			continue
		}
		model := chosen[spec.name]
		if model == "" {
			model = getenv(spec.modelEnv)
		}
		if model == "" {
			fmt.Fprintf(stderr, "classload check: --ai: skipping %s: no model configured (--ai-model %s=name or %s)\n", spec.name, spec.name, spec.modelEnv)
			continue
		}
		c := &ai.Compat{ProviderName: spec.name, Base: spec.base, Key: key, Model: model}
		if err := c.Validate(); err != nil {
			fmt.Fprintf(stderr, "classload check: --ai: skipping %s: %s\n", spec.name, err)
			continue
		}
		ps = append(ps, c)
		keys = append(keys, key)
	}
	if len(ps) == 0 {
		return nil
	}
	r := ai.NewRouter(ps...)
	r.Keys = keys // exact key values are scrubbed from any logged error
	return r
}

func checkErr(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "classload check:", err)
	switch {
	case errors.Is(err, check.ErrRefused):
		return exitRefused
	case errors.Is(err, check.ErrNotImplemented):
		return exitNotReady
	}
	return exitFailed
}

func printCheckPlan(w io.Writer, p check.Plan, agent bool) {
	fmt.Fprintf(w, "target %s, level %s, up to %d requests (nothing sent: dry run)\n", p.Target, p.Level, p.MaxRequests)
	if agent {
		fmt.Fprintln(w, "--agent may add up to 32 verification probes on top; every request still counts against the budget cap")
	}
	fmt.Fprintln(w)
	for _, d := range p.Checks {
		need := ""
		if d.NeedsInput != "" {
			need = "  [needs " + d.NeedsInput + "]"
		}
		fmt.Fprintf(w, "  %-28s %-2s %-8s up to %2d requests%s\n", d.ID, d.Level, d.Severity, d.Requests, need)
	}
	if len(p.Skipped) > 0 {
		fmt.Fprintln(w, "\nnot run:")
		for _, s := range p.Skipped {
			fmt.Fprintf(w, "  %-28s %s\n", s.ID, s.Reason)
		}
	}
	for _, x := range p.Warnings {
		fmt.Fprintln(w, "\nwarning:", x)
	}
}

func printCheckResult(w io.Writer, r *check.Result) {
	fmt.Fprintf(w, "classload check  %s  level %s\n\n", r.Target, r.Level)
	for _, f := range r.Findings {
		fmt.Fprintf(w, "%-8s %-28s %s\n", strings.ToUpper(string(f.Severity)), f.ID, f.Title)
		if f.Evidence != "" {
			// Evidence carries target-controlled bytes (robots.txt lines,
			// error snippets): strip control characters and angle brackets
			// before it reaches a terminal, exactly like notes.
			fmt.Fprintf(w, "         evidence: %s\n", check.Plain(f.Evidence))
		}
		fmt.Fprintf(w, "         fix: %s\n", f.Fix)
		if f.Verified != "" {
			fmt.Fprintf(w, "         probe verdict: %s\n", check.Plain(f.Verified))
		}
		if f.Note != "" {
			// Model and rule text is data: strip control characters and
			// angle brackets before it reaches a terminal.
			fmt.Fprintf(w, "         %s: %s\n", strings.ToLower(check.NoteLabel(f)), check.Plain(f.Note))
		}
	}
	if len(r.Findings) > 0 {
		fmt.Fprintln(w)
	}
	if ch := r.Chains; len(ch) > 0 {
		if len(ch) > check.MaxChains {
			ch = ch[:check.MaxChains]
		}
		fmt.Fprintln(w, "how findings combine:")
		for _, c := range ch {
			fmt.Fprintf(w, "  - %s\n", check.Plain(c))
		}
		fmt.Fprintln(w)
	}
	if a := r.Assist; a != nil {
		fmt.Fprintf(w, "assist: %s mode, %d model calls, %d rule fallbacks, %d agent rounds, %d probes; sent: %s\n", a.Mode, a.Calls, a.Fallbacks, a.Steps, a.Probes, a.Sent)
		if a.PlanWhy != "" {
			fmt.Fprintf(w, "AI planner note (generated text, not advice): %s\n", check.Plain(a.PlanWhy))
		}
		fmt.Fprintln(w)
	}
	for _, x := range r.Warnings {
		fmt.Fprintln(w, "note:", x)
	}
}
