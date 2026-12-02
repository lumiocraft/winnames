package ci

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	a, err := st.Save(&Summary{Name: "smoke test", Duration: 30, Metrics: sum(100, 0, 100).Metrics}, t0)
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := st.Save(&Summary{Name: "smoke test", Metrics: sum(100, 0, 100).Metrics}, t0) // same second
	if a2 == a {
		t.Fatal("must not overwrite")
	}
	b, _ := st.Save(&Summary{Name: "other", Metrics: sum(200, 0.05, 50).Metrics}, t0.Add(time.Hour))
	if _, err := st.Save(&Summary{Name: "empty"}, t0); err == nil {
		t.Fatal("empty run must be refused")
	}
	l, _ := st.List("")
	if len(l) != 3 || l[0].ID != b {
		t.Fatalf("%+v", l)
	}
	if l, _ := st.List("smoke"); len(l) != 2 {
		t.Fatal("filter")
	}
	if err := st.Pin(a); err != nil {
		t.Fatal(err)
	}
	if _, id, _ := st.Load("baseline"); id != a {
		t.Fatal("baseline")
	}
	if _, id, _ := st.Load("latest"); id != b {
		t.Fatal("latest")
	}
	if _, _, err := st.Load("2026"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatal("prefix must be ambiguous", err)
	}
	for _, bad := range []string{"../etc/passwd", "a/b", "..", "x y"} {
		if _, _, err := st.Load(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestCompareRuns(t *testing.T) {
	d := CompareRuns(sum(100, 0.01, 100), sum(150, 0.02, 80))
	var dur, fail, it MetricDiff
	for _, m := range d.Metrics {
		switch m.Name {
		case "http_req_duration":
			dur = m
		case "http_req_failed":
			fail = m
		case "iterations":
			it = m
		}
	}
	p := dur.Stats["p(95)"]
	if p.Delta != 50 || *p.Pct != 50 || p.Better != "a" {
		t.Fatalf("%+v", p)
	}
	if fail.Stats["rate"].Better != "a" {
		t.Fatal("more errors is worse")
	}
	if it.Stats["rate"].Better != "a" {
		t.Fatal("less throughput is worse")
	}
	x := sum(1, 0, 1)
	delete(x.Metrics, "iterations")
	d = CompareRuns(x, sum(1, 0, 1))
	found := false
	for _, m := range d.Metrics {
		if m.Name == "iterations" && m.OnlyIn == "b" {
			found = true
		}
	}
	if !found {
		t.Fatal("only_in")
	}
}

func TestRunsCLI(t *testing.T) {
	d := t.TempDir()
	var o, e bytes.Buffer
	if Runs([]string{"--dir", d, "list"}, &o, &e) != 0 || !strings.Contains(o.String(), "no runs") {
		t.Fatal(o.String(), e.String())
	}
	if Runs([]string{"--dir", d, "compare", "latest", "latest"}, &o, &e) != ExitUsage {
		t.Fatal("compare on empty store must error")
	}
	if Runs([]string{"--dir", d, "bogus"}, &o, &e) != ExitUsage {
		t.Fatal("unknown command")
	}
}

func TestLatestIsLastSavedInSameSecond(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	m := sum(100, 0, 100).Metrics
	st.Save(&Summary{Name: "x", Metrics: m}, t0)
	second, _ := st.Save(&Summary{Name: "x", Metrics: m}, t0)
	time.Sleep(5 * time.Millisecond)
	third, _ := st.Save(&Summary{Name: "x", Metrics: m}, t0)
	got, err := st.Resolve("latest")
	if err != nil || got != third || got == second {
		t.Fatalf("latest = %q, want %q (err %v)", got, third, err)
	}
}
