package cluster

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// TestHelperWorker is not a test: with CL_HELPER_WORKER set, the test binary
// runs as a real, separate worker process.
func TestHelperWorker(t *testing.T) {
	if os.Getenv("CL_HELPER_WORKER") == "" {
		t.Skip("helper process")
	}
	caps := safety.Caps{}
	if v := os.Getenv("CL_MAXVUS"); v != "" {
		fmt.Sscan(v, &caps.MaxVUs)
	}
	w := NewWorkerServer(WorkerOptions{ID: os.Getenv("CL_ID"), Caps: caps, IdleStop: 3 * time.Second,
		CertFile: os.Getenv("CL_CERT"), KeyFile: os.Getenv("CL_KEY"),
		JoinURL: os.Getenv("CL_JOIN"), JoinEvery: 300 * time.Millisecond})
	err := w.ServeReady(context.Background(), "127.0.0.1:0", os.Getenv("CL_TOKEN"), func(a string) { fmt.Println("READY", a) })
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(2)
	}
}

type proc struct {
	cmd *exec.Cmd
	url string
	pid int
}

func startWorker(t *testing.T, env ...string) *proc {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperWorker$")
	cmd.Env = append(os.Environ(), append([]string{"CL_HELPER_WORKER=1", "CL_TOKEN=" + tok}, env...)...)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	ch := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "READY ") {
				ch <- strings.TrimPrefix(sc.Text(), "READY ")
				io.Copy(io.Discard, out)
				return
			}
		}
		ch <- ""
	}()
	select {
	case a := <-ch:
		if a == "" {
			t.Fatal("worker did not start")
		}
		scheme := "http://"
		for _, e := range env {
			if strings.HasPrefix(e, "CL_CERT=") {
				scheme = "https://"
			}
		}
		return &proc{cmd: cmd, url: scheme + a, pid: cmd.Process.Pid}
	case <-time.After(10 * time.Second):
		t.Fatal("worker start timeout")
	}
	return nil
}

func target(t *testing.T) (*httptest.Server, *atomic.Int64) {
	var hits atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(5 * time.Millisecond)
		w.Write([]byte("ok"))
	}))
	t.Cleanup(s.Close)
	return s, &hits
}

const tok = "0123456789abcdef0123"

func testPlan(url string, vus int, d time.Duration) *spec.Test {
	return &spec.Test{Name: "t", Target: spec.Target{BaseURL: url},
		Scenarios: []spec.Scenario{{Name: "browse", Workload: spec.Workload{Model: "closed", VUs: vus, Duration: spec.Duration(d)},
			Steps: []spec.Step{{Name: "home", HTTP: &spec.HTTPStep{Path: "/"}}}}}}
}

func cluster(t *testing.T, mod func(*Options)) *Cluster {
	o := Options{Token: tok, StartDelay: time.Second, PollEvery: 300 * time.Millisecond, LostAfter: 2 * time.Second}
	if mod != nil {
		mod(&o)
	}
	c, err := NewCluster(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func urls(ps ...*proc) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.url)
	}
	return out
}
