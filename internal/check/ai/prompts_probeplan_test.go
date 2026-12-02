package ai

import (
	"errors"
	"strings"
	"testing"
)

var probeMenu = map[string][]string{
	"hdr.nosniff.missing": {"probe.repeat-path"},
	"exp.trace.enabled":   {"probe.trace-second-path"},
	"redir.open":          {"probe.redirect-variant"},
}

func probesForTest(id string) []string { return probeMenu[id] }

func TestValidateProbePlanAcceptsFencedAndNoisy(t *testing.T) {
	text := "Sure! Here is the plan:\n```json\n{\"probes\":[{\"id\":\"probe.repeat-path\",\"for\":\"hdr.nosniff.missing\"}],\"why\":\"cheap\"}\n```\nHope that helps."
	p, err := ValidateProbePlan(text, []string{"hdr.nosniff.missing"}, probesForTest)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Probes) != 1 || p.Probes[0].ID != "probe.repeat-path" || p.Why != "cheap" {
		t.Errorf("%+v", p)
	}
}

func TestValidateProbePlanRejectsUnknownIDs(t *testing.T) {
	findings := []string{"hdr.nosniff.missing"}
	for name, text := range map[string]string{
		"unknown finding": `{"probes":[{"id":"probe.repeat-path","for":"hdr.csp.missing"}]}`,
		"unknown probe":   `{"probes":[{"id":"probe.delete-everything","for":"hdr.nosniff.missing"}]}`,
		"probe wrong for": `{"probes":[{"id":"probe.trace-second-path","for":"hdr.nosniff.missing"}]}`,
		"garbage":         `not json at all`,
		"two objects":     `{"probes":[]} {"probes": null}`,
	} {
		if _, err := ValidateProbePlan(text, findings, probesForTest); !errors.Is(err, ErrBadOutput) {
			t.Errorf("%s: err %v, want ErrBadOutput", name, err)
		}
	}
}

func TestValidateProbePlanDedupesAndCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"probes":[`)
	for i := 0; i < MaxProbesPerRound+4; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"id":"probe.repeat-path","for":"hdr.nosniff.missing"}`)
	}
	// Distinct second pick so the cap has something to count after dedupe.
	b.WriteString(`,{"id":"probe.trace-second-path","for":"exp.trace.enabled"}]}`)
	findings := []string{"hdr.nosniff.missing", "exp.trace.enabled"}
	p, err := ValidateProbePlan(b.String(), findings, probesForTest)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Probes) != 2 {
		t.Errorf("dupes not collapsed: %+v", p.Probes)
	}
}

func TestValidateProbePlanScrubsWhy(t *testing.T) {
	long := strings.Repeat("x", 500)
	p, err := ValidateProbePlan(`{"probes":[],"why":"`+long+`"}`, nil, probesForTest)
	if err != nil {
		t.Fatal(err)
	}
	if p.Why != "" {
		t.Errorf("over-cap why kept: %d chars", len(p.Why))
	}
	p, err = ValidateProbePlan(`{"probes":[],"why":"drop \u001b[2J this"}`, nil, probesForTest)
	if err != nil {
		t.Fatal(err)
	}
	if p.Why != "" {
		t.Errorf("control chars in why kept: %q", p.Why)
	}
}

func TestValidateProbePlanEmptyIsFine(t *testing.T) {
	p, err := ValidateProbePlan(`{"probes":[],"why":"nothing worth probing"}`, nil, probesForTest)
	if err != nil || len(p.Probes) != 0 {
		t.Errorf("%v %+v", err, p)
	}
}
