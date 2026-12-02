package engine

import (
	"strings"
	"testing"
)

func stubGen(s genSample) func() {
	old := readGenSample
	readGenSample = func() genSample { return s }
	return func() { readGenSample = old }
}

func TestGenSaturationCPUStreak(t *testing.T) {
	defer stubGen(genSample{cpuPct: 95, rssMB: 100, fds: 10, fdSoft: 1024, goroutines: 20})()
	var g genState
	for i := 0; i < 2; i++ {
		_, _, _, _, sat, _ := g.update(0)
		if sat {
			t.Fatalf("saturated after %d hot ticks, need 3", i+1)
		}
	}
	_, _, _, _, sat, why := g.update(0)
	if !sat || !strings.Contains(why, "CPU") {
		t.Errorf("third hot tick: sat=%v why=%q", sat, why)
	}
}

func TestGenSaturationFDs(t *testing.T) {
	defer stubGen(genSample{cpuPct: 10, rssMB: 100, fds: 950, fdSoft: 1024, goroutines: 20})()
	var g genState
	_, _, _, _, sat, why := g.update(0)
	if !sat || !strings.Contains(why, "file descriptors") {
		t.Errorf("fd saturation: sat=%v why=%q", sat, why)
	}
}

func TestGenSaturationDropped(t *testing.T) {
	defer stubGen(genSample{cpuPct: 10, rssMB: 100, fds: 10, fdSoft: 1024, goroutines: 20})()
	var g genState
	_, _, _, _, sat, why := g.update(7)
	if !sat || !strings.Contains(why, "scheduler") {
		t.Errorf("dropped saturation: sat=%v why=%q", sat, why)
	}
}

func TestGenHealthy(t *testing.T) {
	defer stubGen(genSample{cpuPct: 40, rssMB: 100, fds: 10, fdSoft: 1024, goroutines: 20})()
	var g genState
	for i := 0; i < 5; i++ {
		cpu, rss, fds, gr, sat, why := g.update(0)
		if sat || why != "" {
			t.Fatalf("healthy generator flagged: %q", why)
		}
		if cpu != 40 || rss != 100 || fds != 10 || gr != 20 {
			t.Fatalf("fields not passed through: %v %v %v %v", cpu, rss, fds, gr)
		}
	}
}

func TestGenRealSampleSane(t *testing.T) {
	s := realGenSample()
	if s.goroutines < 1 {
		t.Error("goroutines")
	}
	if s.rssMB <= 0 {
		t.Error("rss")
	}
	// cpuPct may be -1 on the first read; fds may be -1 off linux.
	if s.cpuPct < -1 || s.cpuPct > 100 {
		t.Errorf("cpuPct %v out of range", s.cpuPct)
	}
	if s.fds == 0 && s.fdSoft != 0 {
		t.Error("fds read as 0 with a known limit")
	}
}
