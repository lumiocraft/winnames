package ci

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateFailsAnInterruptedRun(t *testing.T) {
	s := &Summary{Name: "x", Duration: 5, Interrupted: true, Metrics: map[string]Metric{"http_req_failed": {Count: 10, Rate: 0}}}
	b, _ := json.Marshal(s)
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Gate([]string{"--summary", p, "--threshold", "http_req_failed:rate<0.5"}, &out, &errb)
	if code != ExitThreshold {
		t.Fatalf("exit %d, want %d\n%s%s", code, ExitThreshold, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "interrupted") {
		t.Fatalf("verdict does not say why:\n%s", out.String())
	}
}

func TestLoadSummaryRejectsAnArrayInPlainWords(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.json")
	if err := os.WriteFile(p, []byte("[1,2]"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadSummary(p)
	if err == nil || !strings.Contains(err.Error(), "not a run summary") || strings.Contains(err.Error(), "ci.Summary") {
		t.Fatalf("got %v", err)
	}
}
