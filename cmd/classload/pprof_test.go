package main

import (
	"io"
	"testing"
)

func TestPprofLoopbackOnly(t *testing.T) {
	if _, err := startPprof("0.0.0.0:6060", io.Discard); err == nil {
		t.Fatal("non-loopback must be refused")
	}
	if _, err := startPprof("example.com:6060", io.Discard); err == nil {
		t.Fatal("remote host must be refused")
	}
	stop, err := startPprof("127.0.0.1:0", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := startPprof("", io.Discard); err != nil {
		t.Fatal("empty means off")
	}
}
