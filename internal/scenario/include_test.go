package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

// loadIn writes extra files into dir, then loads mainYAML as dir/t.yaml.
func loadIn(t *testing.T, dir, mainYAML string, files map[string]string) (*spec.Test, error) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Load(filepath.Join(dir, "t.yaml"), strings.NewReader(mainYAML))
}

const incBase = `name: t
target: {base_url: "http://127.0.0.1:1"}
scenarios:
  - name: s
    workload: {model: closed, vus: 1, iterations: 3}
    steps:
      - {name: x, include: "inc.yaml"}
`

func TestIncludeExpands(t *testing.T) {
	dir := t.TempDir()
	inc := "- {name: one, http: {path: /one}}\n- {name: two, http: {path: /two}}\n"
	test, err := loadIn(t, dir, incBase, map[string]string{"inc.yaml": inc})
	if err != nil {
		t.Fatal(err)
	}
	steps := test.Scenarios[0].Steps
	if len(steps) != 2 || steps[0].Name != "one" || steps[1].Name != "two" {
		t.Fatalf("include did not expand: %+v", steps)
	}
}

func TestIncludeMapFileAndGroup(t *testing.T) {
	dir := t.TempDir()
	inc := "steps:\n  - {name: one, http: {path: /one}}\n  - {name: two, group: own, http: {path: /two}}\n"
	y := strings.Replace(incBase, `{name: x, include: "inc.yaml"}`, `{name: x, group: g, include: "inc.yaml"}`, 1)
	test, err := loadIn(t, dir, y, map[string]string{"inc.yaml": inc})
	if err != nil {
		t.Fatal(err)
	}
	steps := test.Scenarios[0].Steps
	if steps[0].Group != "g" {
		t.Fatalf("the include step's group must apply: %+v", steps[0])
	}
	if steps[1].Group != "own" {
		t.Fatalf("a step's own group wins: %+v", steps[1])
	}
}

func TestIncludeNestedAndRebase(t *testing.T) {
	dir := t.TempDir()
	y := strings.Replace(incBase, `"inc.yaml"`, `"sub/a.yaml"`, 1)
	a := "- {name: deep, include: \"b.yaml\"}\n"
	b := "- {name: leaf, http: {method: POST, path: /p, body_file: \"p.txt\"}}\n"
	test, err := loadIn(t, dir, y, map[string]string{"sub/a.yaml": a, "sub/b.yaml": b, "sub/p.txt": "{}"})
	if err != nil {
		t.Fatal(err)
	}
	steps := test.Scenarios[0].Steps
	if len(steps) != 1 || steps[0].Name != "leaf" {
		t.Fatalf("nested include did not expand: %+v", steps)
	}
	if bf := steps[0].HTTP.BodyFile; bf != "sub/p.txt" {
		t.Fatalf("body_file was not rebased to the root: %q", bf)
	}
}

func TestIncludeCycleRefused(t *testing.T) {
	dir := t.TempDir()
	a := "- {name: x, include: \"b.yaml\"}\n"
	b := "- {name: y, include: \"inc.yaml\"}\n" // back to the first file: a cycle
	_, err := loadIn(t, dir, incBase, map[string]string{"inc.yaml": a, "b.yaml": b})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("want a cycle error, got %v", err)
	}
}

func TestIncludeDepthRefused(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{}
	prev := "inc.yaml"
	for i := 1; i <= 5; i++ {
		name := "i" + string(rune('0'+i)) + ".yaml"
		files[prev] = "- {name: d" + string(rune('0'+i)) + ", include: \"" + name + "\"}\n"
		prev = name
	}
	files[prev] = "- {name: leaf, http: {path: /}}\n"
	_, err := loadIn(t, dir, incBase, files)
	if err == nil || !strings.Contains(err.Error(), "nested more than") {
		t.Fatalf("want a depth error, got %v", err)
	}
}

func TestIncludeEscapeRefused(t *testing.T) {
	dir := t.TempDir()
	y := strings.Replace(incBase, `"inc.yaml"`, `"../outside.yaml"`, 1)
	_, err := loadIn(t, dir, y, nil)
	if err == nil || !strings.Contains(err.Error(), "leaves") {
		t.Fatalf("want an escape error, got %v", err)
	}
}

func TestIncludeTooBigRefused(t *testing.T) {
	dir := t.TempDir()
	big := "# " + strings.Repeat("x", 1<<20) + "\n- {name: a, http: {path: /}}\n"
	_, err := loadIn(t, dir, incBase, map[string]string{"inc.yaml": big})
	if err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("want a size error, got %v", err)
	}
}

func TestIncludeMustStandAlone(t *testing.T) {
	dir := t.TempDir()
	y := strings.Replace(incBase, `{name: x, include: "inc.yaml"}`,
		`{name: x, include: "inc.yaml", http: {path: /x}}`, 1)
	_, err := loadIn(t, dir, y, map[string]string{"inc.yaml": "- {name: a, http: {path: /}}\n"})
	if err == nil || !strings.Contains(err.Error(), "stand alone") {
		t.Fatalf("want a stand-alone error, got %v", err)
	}
}

// Table of invalid tests: each must be refused at load with the fragment.
func TestValidateNewFields(t *testing.T) {
	cases := []struct {
		name, y, want string
	}{
		{"body and form", "steps: [{name: a, http: {method: POST, path: /, body: x, form: {a: b}}}]", "only one of"},
		{"get with form", "steps: [{name: a, http: {method: GET, path: /, form: {a: b}}}]", "cannot carry"},
		{"multipart part without value", "steps: [{name: a, http: {method: POST, path: /, multipart: [{name: p}]}}]", "exactly one of value or file"},
		{"extract required and default", "steps: [{name: a, http: {path: /}, extract: [{var: v, from: status, required: true, default: x}]}]", "cannot be combined"},
		{"extract bad from", "steps: [{name: a, http: {path: /}, extract: [{var: v, from: bogus}]}]", "is not one of"},
		{"extract regex without group", "steps: [{name: a, http: {path: /}, extract: [{var: v, from: body_regex, expr: \"abc\"}]}]", "exactly one (group)"},
		{"record undeclared metric", "metrics: []\nscenarios: [{name: s, workload: {model: closed, vus: 1, iterations: 1}, steps: [{name: a, http: {path: /}, record: [{metric: m, from: status}]}]}]", "not declared"},
		{"bad metric name", "metrics: [{name: \"bad-name\", kind: counter}]", "letters, digits and _"},
		{"metric shadows built-in", "metrics: [{name: http_reqs, kind: counter}]", "built-in"},
		{"record count on gauge", "metrics: [{name: m, kind: gauge}]", "counter or rate"},
		{"negative weight", "weight: -1", "weight cannot be negative"},
		{"group in setup", "setup: [{name: su, group: g, http: {path: /}}]", "not available in"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var y string
			switch c.name {
			case "record undeclared metric":
				y = "name: t\ntarget: {base_url: \"http://127.0.0.1:1\"}\n" + c.y + "\n"
			case "bad metric name", "metric shadows built-in":
				y = withSteps(c.y, "steps: [{name: a, http: {path: /}}]")
			case "record count on gauge":
				y = withSteps(c.y, "steps: [{name: a, http: {path: /}, record: [{metric: m, from: count}]}]")
			case "negative weight":
				y = strings.Replace(base, "workload: {model: closed, vus: 2, duration: 5s}", "weight: -1\n    workload: {model: closed, vus: 2, duration: 5s}", 1)
			case "group in setup":
				y = strings.Replace(base, "scenarios:", c.y+"\nscenarios:", 1)
			default:
				y = withSteps("", c.y)
			}
			if _, err := Load("t.yaml", strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
}

// withSteps builds a minimal test with the given metrics and steps YAML fragments.
func withSteps(metricsFrag, stepsFrag string) string {
	y := "name: t\ntarget: {base_url: \"http://127.0.0.1:1\"}\n"
	if metricsFrag != "" {
		y += metricsFrag + "\n"
	}
	return y + "scenarios:\n  - name: s\n    workload: {model: closed, vus: 1, iterations: 1}\n    " + stepsFrag + "\n"
}

func TestPacingOnOpenRefused(t *testing.T) {
	y := strings.Replace(base, "workload: {model: closed, vus: 2, duration: 5s}",
		"pacing: 1s\n    workload: {model: open, rate: 10, duration: 5s}", 1)
	if _, err := Load("t.yaml", strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), "pacing belongs to the closed model") {
		t.Fatalf("want a pacing error, got %v", err)
	}
}

func TestWeightedFollowerWithWorkloadRefused(t *testing.T) {
	y := `name: t
target: {base_url: "http://127.0.0.1:1"}
scenarios:
  - name: a
    weight: 3
    workload: {model: closed, vus: 1, iterations: 5}
    steps: [{name: sa, http: {path: /}}]
  - name: b
    weight: 1
    workload: {model: closed, vus: 1, duration: 5s}
    steps: [{name: sb, http: {path: /}}]
`
	if _, err := Load("t.yaml", strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), "share the workload") {
		t.Fatalf("want a shared-workload error, got %v", err)
	}
}

func TestWarmupNotShorterThanScenarioRefused(t *testing.T) {
	y := strings.Replace(base, "scenarios:", "warmup: 10s\nscenarios:", 1)
	if _, err := Load("t.yaml", strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), "not shorter") {
		t.Fatalf("want a warmup error, got %v", err)
	}
	ok := strings.Replace(base, "scenarios:", "warmup: 1s\nscenarios:", 1)
	if _, err := Load("t.yaml", strings.NewReader(ok)); err != nil {
		t.Fatal(err)
	}
}

func TestThresholdOnCustomAndGroupMetrics(t *testing.T) {
	y := `name: t
target: {base_url: "http://127.0.0.1:1"}
metrics: [{name: my_m, kind: counter}]
thresholds:
  - {metric: my_m, agg: count, op: ">=", value: 1}
  - {metric: group_duration, agg: p95, op: "<", value: 900}
scenarios:
  - name: s
    workload: {model: closed, vus: 1, iterations: 1}
    steps: [{name: a, group: g, http: {path: /}, record: [{metric: my_m, from: count}]}]
`
	if _, err := Load("t.yaml", strings.NewReader(y)); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(y, "metric: my_m, agg: count", "metric: nope, agg: count", 1)
	if _, err := Load("t.yaml", strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "is not one of") {
		t.Fatalf("want an unknown metric error, got %v", err)
	}
}

// Variables a setup step extracts and a scenario's env are known to the
// template validator, so steps may use them without a false "not defined".
func TestSetupExtractAndEnvAreKnownVars(t *testing.T) {
	y := `name: t
target: {base_url: "http://127.0.0.1:1"}
setup:
  - {name: su, http: {path: /login}, extract: [{var: tok, from: body_json, expr: token}]}
scenarios:
  - name: s
    workload: {model: closed, vus: 1, iterations: 1}
    env: {who: a}
    steps: [{name: a, http: {path: "/x/{{tok}}/{{who}}"}}]
`
	if _, err := Load("t.yaml", strings.NewReader(y)); err != nil {
		t.Fatal(err)
	}
}
