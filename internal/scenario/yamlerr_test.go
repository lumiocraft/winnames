package scenario

import (
	"strings"
	"testing"
)

func loadErr(t *testing.T, src string) string {
	t.Helper()
	_, err := Load("t.yaml", strings.NewReader(src))
	if err == nil {
		t.Fatalf("expected an error for:\n%s", src)
	}
	return err.Error()
}

func TestYAMLErrorsUsePlainWords(t *testing.T) {
	base := "name: x\ntarget: {base_url: \"http://127.0.0.1:1\"}\n"
	cases := []struct {
		name, src string
		want      []string
	}{
		{"list root", "- a\n- b\n", []string{"the test file must be a mapping", "this is a list"}},
		{"threshold as text", base + "thresholds: [\"p95<>5\"]\nscenarios: []\n", []string{"a threshold must be a mapping", "metric", "the text `p95<>5`"}},
		{"typo", base + "scenarios:\n  - name: a\n    workload: {model: closed, vus: 1, duraton: 1s}\n    steps: [{name: s, http: {path: /}}]\n", []string{"field duraton is not a known setting of workload", "did you mean duration?"}},
		{"unrelated key lists the known ones", base + "scenarios:\n  - name: a\n    workload: {model: closed, vus: 1, duration: 1s}\n    steps: [{name: s, http: {path: /}, checks: [{status: \"200\"}]}]\n", []string{"is not a known setting of check", "known:", "kind"}},
	}
	for _, c := range cases {
		got := loadErr(t, c.src)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q missing %q", c.name, got, w)
			}
		}
		for _, bad := range []string{"spec.", "!!", "unmarshal", "not found in type"} {
			if strings.Contains(got, bad) {
				t.Errorf("%s: %q still has %q", c.name, got, bad)
			}
		}
	}
}

func TestDidYouMean(t *testing.T) {
	keys := []string{"duration", "vus", "model"}
	if g := didYouMean("duraton", keys); g != "duration" {
		t.Errorf("got %q", g)
	}
	if g := didYouMean("zzzzzz", keys); g != "" {
		t.Errorf("far word got a suggestion: %q", g)
	}
}
