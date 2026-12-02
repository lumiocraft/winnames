package ci

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// Exit codes of the gate. They match what pipelines expect.
const (
	ExitPass       = 0
	ExitThreshold  = 1 // architecture: 1 = a threshold failed
	ExitRegression = 1 // a regression also exits 1; the printed line says which
	ExitUsage      = 2
)

// Gate implements `classload gate`: read a run summary, apply thresholds and
// an optional baseline comparison, write JUnit, return an exit code.
func Gate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var th, rg multi
	sum := fs.String("summary", "", "run summary JSON (required)")
	base := fs.String("baseline", "", "baseline summary JSON to compare against")
	junit := fs.String("junit", "", "write JUnit XML to this file")
	asJSON := fs.Bool("json", false, "print the verdict as JSON")
	ghAnn := fs.Bool("github", false, "print GitHub Actions annotations and step summary")
	hook := fs.String("webhook", "", "POST the verdict to this Slack-style webhook URL")
	prom := fs.String("prometheus", "", "write the summary in Prometheus text format to this file")
	fs.Var(&th, "threshold", "metric:expr, e.g. http_req_duration:p(95)<500 (repeatable)")
	fs.Var(&rg, "regression", "metric:stat:+10% (repeatable, needs --baseline)")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "classload gate:", err); return ExitUsage }
	if *sum == "" {
		return fail(fmt.Errorf("--summary is required"))
	}
	if len(th) == 0 && len(rg) == 0 {
		return fail(fmt.Errorf("nothing to check: give --threshold and/or --regression"))
	}
	if len(rg) > 0 && *base == "" {
		return fail(fmt.Errorf("--regression needs --baseline"))
	}
	cur, err := LoadSummary(*sum)
	if err != nil {
		return fail(err)
	}
	ts, err := ParseSet(th)
	if err != nil {
		return fail(err)
	}
	rules, err := ParseRules(rg)
	if err != nil {
		return fail(err)
	}
	res, tOK := Evaluate(cur, ts)
	var fnd []Finding
	rOK := true
	if *base != "" && len(rules) > 0 {
		b, err := LoadSummary(*base)
		if err != nil {
			return fail(err)
		}
		fnd, rOK = Compare(b, cur, rules)
	}
	if *junit != "" {
		f, err := os.Create(*junit)
		if err != nil {
			return fail(err)
		}
		err = WriteJUnit(f, cur, res, fnd)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fail(err)
		}
	}
	code := ExitPass
	if cur.Interrupted {
		code = ExitThreshold
	} else if !tOK {
		code = ExitThreshold
	} else if !rOK {
		code = ExitRegression
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		out := map[string]any{"pass": code == 0, "exit_code": code, "thresholds": res, "regressions": fnd}
		if cur.Interrupted {
			out["interrupted"] = true
		}
		enc.Encode(out)
	} else {
		if cur.Interrupted {
			fmt.Fprintln(stdout, "FAIL  the run was interrupted before its planned end: its numbers are partial, so it cannot pass")
		}
		for _, r := range res {
			mark := "PASS"
			if !r.Pass {
				mark = "FAIL"
			}
			if r.Error != "" {
				fmt.Fprintf(stdout, "%s  %s %s  (%s)\n", mark, r.Metric, r.Expr, r.Error)
			} else {
				fmt.Fprintf(stdout, "%s  %s %s  (actual %s)\n", mark, r.Metric, r.Expr, trim(r.Actual))
			}
		}
		for _, f := range fnd {
			mark := "PASS"
			if f.Regressed {
				mark = "FAIL"
			}
			fmt.Fprintf(stdout, "%s  regression %s\n", mark, f)
		}
	}
	if *prom != "" {
		f, err := os.Create(*prom)
		if err != nil {
			return fail(err)
		}
		werr := WritePrometheus(f, cur)
		f.Close()
		if werr != nil {
			return fail(werr)
		}
	}
	if *hook != "" {
		if err := Notify(*hook, VerdictText(cur, res, fnd)); err != nil {
			fmt.Fprintln(stderr, "classload gate: webhook:", err) // never changes the verdict
		}
	}
	if *ghAnn {
		githubOut(stdout, res, fnd, code)
	}
	return code
}

// githubOut emits ::error annotations and appends a Markdown table to
// $GITHUB_STEP_SUMMARY when it is set.
func githubOut(stdout io.Writer, res []Result, fnd []Finding, code int) {
	var md strings.Builder
	md.WriteString("### classload gate: ")
	if code == 0 {
		md.WriteString("passed\n\n")
	} else {
		md.WriteString("failed\n\n")
	}
	md.WriteString("| Check | Result | Actual |\n|---|---|---|\n")
	for _, r := range res {
		v := "pass"
		if !r.Pass {
			v = "**fail**"
			fmt.Fprintf(stdout, "::error title=classload threshold::%s %s failed (actual %s)\n", r.Metric, r.Expr, trim(r.Actual))
		}
		fmt.Fprintf(&md, "| `%s %s` | %s | %s |\n", r.Metric, r.Expr, v, trim(r.Actual))
	}
	for _, f := range fnd {
		v := "pass"
		if f.Regressed {
			v = "**fail**"
			fmt.Fprintf(stdout, "::error title=classload regression::%s\n", f)
		}
		fmt.Fprintf(&md, "| regression `%s %s` | %s | %+.1f%% |\n", f.Metric, f.Stat, v, f.ChangePct)
	}
	if p := os.Getenv("GITHUB_STEP_SUMMARY"); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			f.WriteString(md.String())
			f.Close()
		}
	}
}
