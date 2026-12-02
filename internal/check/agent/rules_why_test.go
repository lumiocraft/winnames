package agent

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/check"
)

func TestRuleNoteFitsTheFinding(t *testing.T) {
	notes, _ := RuleExplain([]check.Finding{
		{ID: "hdr.ratelimit.missing", Category: check.CatHeaders},
		{ID: "hdr.framing.missing", Category: check.CatHeaders},
	})
	if n := notes["hdr.ratelimit.missing"]; strings.Contains(n, "framing") || strings.Contains(n, "protections") || n == "" {
		t.Errorf("rate-limit note does not fit: %q", n)
	}
	if !strings.Contains(notes["hdr.framing.missing"], "framing") {
		t.Errorf("framing finding lost its category note: %q", notes["hdr.framing.missing"])
	}
}
