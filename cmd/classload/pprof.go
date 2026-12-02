package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
)

// startPprof serves Go's profiling endpoints on a loopback address, so heap
// and goroutine snapshots of the generator can be taken during a run. It is
// off unless the flag is given, and it refuses any non-loopback address:
// profiles reveal memory contents.
func startPprof(addr string, stderr io.Writer) (func(), error) {
	if addr == "" {
		return func() {}, nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("--pprof %q: %v (use 127.0.0.1:PORT)", addr, err)
	}
	if h, err := safety.CanonHost(host); err != nil || !safety.IsLocal(h) {
		return nil, fmt.Errorf("--pprof must be a loopback address such as 127.0.0.1:6060, got %q", addr)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	fmt.Fprintln(stderr, "pprof on http://"+ln.Addr().String()+"/debug/pprof/ (loopback only)")
	return func() { srv.Close() }, nil
}
