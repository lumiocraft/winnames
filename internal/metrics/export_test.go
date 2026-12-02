package metrics

import (
	"encoding/json"
	"math/rand"
	"testing"
	"time"
)

func fill(s *Store, seed int64, n int, t0 time.Time) {
	r := rand.New(rand.NewSource(seed))
	for i := 0; i < n; i++ {
		d := time.Duration(1+r.Intn(400)) * time.Millisecond
		st := Sample{Scenario: "s", Step: []string{"a", "b"}[i%2], Intended: t0, Start: t0, End: t0.Add(d), Status: 200, BytesIn: 10}
		if i%17 == 0 {
			st.Err, st.Status = ErrStatus, 500
		}
		s.Record(st)
	}
	s.Iteration("s", true)
	s.Check(true)
	s.VUs("s", 5)
}

func TestMergeEqualsOneStore(t *testing.T) {
	t0 := time.Now()
	one, a, b := NewStore(), NewStore(), NewStore()
	fill(one, 1, 3000, t0)
	fill(one, 2, 5000, t0)
	fill(a, 1, 3000, t0)
	fill(b, 2, 5000, t0)
	got := Merge(a.Export(), b.Export()).Snapshot()
	want := one.Snapshot()
	if got.Total.Count != want.Total.Count || got.Total.Failed != want.Total.Failed {
		t.Fatalf("counts %+v vs %+v", got.Total.Count, want.Total.Count)
	}
	if got.Total.Response != want.Total.Response || got.Total.Service != want.Total.Service {
		t.Fatalf("percentiles differ:\n%+v\n%+v", got.Total.Response, want.Total.Response)
	}
	if got.ByStep[Series{"s", "a"}].Service != want.ByStep[Series{"s", "a"}].Service {
		t.Fatal("per-step differ")
	}
	if got.Iterations != 2 {
		t.Fatalf("iterations %d", got.Iterations)
	}
	if got.Total.Status[500] != want.Total.Status[500] {
		t.Fatal("status")
	}
}

func TestExportSurvivesJSONAndSubtracts(t *testing.T) {
	t0 := time.Now()
	s := NewStore()
	fill(s, 3, 1000, t0)
	e1 := s.Export()
	fill(s, 4, 500, t0)
	e2 := s.Export()
	b, _ := json.Marshal(e2)
	var back Export
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Total.Response.Dist() != s.Snapshot().Total.Response {
		t.Fatal("round trip changed the histogram")
	}
	diff := back.Total.Response.Sub(e1.Total.Response)
	if diff.Total() != 500 {
		t.Fatalf("diff has %d samples, want 500", diff.Total())
	}
	if len(b) > 200_000 {
		t.Fatalf("export is %d bytes, too big to poll every second", len(b))
	}
}
