package main

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/cluster"
)

func TestClusterRPSNote(t *testing.T) {
	det := &cluster.Detail{Workers: []cluster.WorkerResult{
		{URL: "https://a:1", AvgRPS: 1900, CapRPS: 2000},
		{URL: "https://b:1", AvgRPS: 500, CapRPS: 2000},
		{URL: "https://c:1", AvgRPS: 5000},
	}}
	n := clusterRPSNote(det)
	if !strings.Contains(n, "https://a:1") || strings.Contains(n, "https://b:1") || strings.Contains(n, "https://c:1") {
		t.Fatalf("note: %q", n)
	}
	det.Workers = det.Workers[1:]
	if clusterRPSNote(det) != "" {
		t.Fatal("no worker near its cap, so no note")
	}
}
