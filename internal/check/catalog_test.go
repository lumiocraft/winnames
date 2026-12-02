package check

import (
	"regexp"
	"strings"
	"testing"
)

func TestCatalogIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	idRe := regexp.MustCompile(`^[a-z]+(\.[a-z0-9-]+){1,3}$`)
	for _, d := range Catalog {
		if !idRe.MatchString(d.ID) {
			t.Errorf("bad id %q", d.ID)
		}
		if seen[d.ID] {
			t.Errorf("duplicate id %s", d.ID)
		}
		seen[d.ID] = true
		if d.Title == "" || d.What == "" || d.Fix == "" || d.Safety == "" {
			t.Errorf("%s: title, what, fix and safety must be filled", d.ID)
		}
		if !strings.HasPrefix(d.Ref, "https://") {
			t.Errorf("%s: ref must be an https URL", d.ID)
		}
		switch d.Severity {
		case Critical, High, Medium, Low, Info:
		default:
			t.Errorf("%s: bad severity %q", d.ID, d.Severity)
		}
		if d.Level < L0 || d.Level > L2 {
			t.Errorf("%s: bad level", d.ID)
		}
		if d.Level == L0 && d.Requests > 5 {
			t.Errorf("%s: L0 check may use at most 5 requests, has %d", d.ID, d.Requests)
		}
		if d.Level == L1 && d.Requests > 60 {
			t.Errorf("%s: L1 check may use at most 60 requests, has %d", d.ID, d.Requests)
		}
		if d.Level == L2 && d.Requests > 200 {
			t.Errorf("%s: L2 check may open at most 200 connections, has %d", d.ID, d.Requests)
		}
		if d.Level == L1 && strings.Contains(strings.ToLower(d.Safety), "wordlist") && !strings.Contains(strings.ToLower(d.Safety), "not a wordlist") && !strings.Contains(strings.ToLower(d.Safety), "never uses a password list") {
			t.Errorf("%s: safety text mentions a wordlist", d.ID)
		}
	}
	if len(Catalog) < 30 {
		t.Errorf("catalogue shrank to %d", len(Catalog))
	}
}

func TestNoCheckSendsDestructiveMethods(t *testing.T) {
	for _, d := range Catalog {
		for _, bad := range []string{"sends DELETE", "sends PUT", "sends PATCH", "payload:"} {
			if strings.Contains(strings.ToLower(d.What), strings.ToLower(bad)) {
				t.Errorf("%s: %q", d.ID, bad)
			}
		}
	}
	if len(Excluded) < 8 {
		t.Error("exclusion list too short")
	}
}

func TestSeverityRank(t *testing.T) {
	if !(Critical.Rank() > High.Rank() && High.Rank() > Medium.Rank() && Medium.Rank() > Low.Rank() && Low.Rank() > Info.Rank()) {
		t.Fatal("rank order broken")
	}
}
