package ci

// The breakpoint knee rides into -summary-json.

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
)

func TestFromResultKnee(t *testing.T) {
	r := groupedResult()
	if s := FromResult("t", r); s.Knee != nil {
		t.Fatalf("no abort: knee %+v, want nil", s.Knee)
	}
	r.State = engine.StateAborted
	r.AbortedBy = "http_req_failed rate < 0.1"
	r.Knee = &engine.KneeInfo{Rate: 142.5, VUs: 37, At: 12 * time.Second, Threshold: r.AbortedBy}
	s := FromResult("t", r)
	if s.Knee == nil {
		t.Fatal("aborted run: knee missing from summary")
	}
	if s.Knee.Rate != 142.5 || s.Knee.VUs != 37 || s.Knee.At != 12 || s.Knee.Threshold != r.AbortedBy {
		t.Errorf("knee %+v", s.Knee)
	}
}
