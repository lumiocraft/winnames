package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

func TestFeederStrategyAndSize(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "u.csv"), []byte("name\na\nb\n"), 0o600)
	tt := &spec.Test{BaseDir: d, Feeders: []spec.Feeder{{Name: "u", File: "u.csv", Strategy: "shuffle"}}}
	if _, err := loadFeeders(tt); err == nil {
		t.Fatal("unknown strategy must be an error")
	}
	tt.Feeders[0].Strategy = "queue"
	f, err := loadFeeders(tt)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := f["u"].Next(0); !ok || r["name"] != "a" {
		t.Fatalf("%v %v", r, ok)
	}
}
