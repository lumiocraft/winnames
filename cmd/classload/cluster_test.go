package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/spec"
)

const ctok = "0123456789abcdef0123"

func startWorkers(t *testing.T, n int, extra ...string) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var urls []string
	for i := 0; i < n; i++ {
		ch := make(chan string, 1)
		args := append([]string{"--listen", "127.0.0.1:0", "--id", fmt.Sprintf("w%d", i)}, extra...)
		go cmdWorkerCtx(ctx, args, &bytes.Buffer{}, &bytes.Buffer{}, func(a string) { ch <- a })
		select {
		case a := <-ch:
			urls = append(urls, "http://"+a)
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not start")
		}
	}
	return urls
}

func TestRunAcrossThreeWorkersOnMock(t *testing.T) {
	t.Setenv("CLASSLOAD_TOKEN", ctok)
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	urls := startWorkers(t, 3)
	f := filepath.Join(t.TempDir(), "t.yaml")
	os.WriteFile(f, []byte(yamlFor(srv.URL, 4)), 0o600)
	var out, errb bytes.Buffer
	code := cmdRun([]string{f, "--workers", strings.Join(urls, ","), "-v", "--quiet"}, &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errb.String())
	}
	s := out.String()
	for _, want := range []string{"cluster   3 workers", "workers", "skew="} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, u := range urls {
		if !strings.Contains(s, u) {
			t.Errorf("worker %s not in breakdown", u)
		}
	}
	t.Log("\n" + s)
}

func TestClusterRefusals(t *testing.T) {
	t.Setenv("CLASSLOAD_TOKEN", ctok)
	urls := startWorkers(t, 1)
	dir := t.TempDir()
	f := filepath.Join(dir, "bad.yaml")
	os.WriteFile(f, []byte(yamlFor("https://duoforge.online", 2)), 0o600)
	var out, errb bytes.Buffer
	if code := cmdRun([]string{f, "--workers", urls[0], "--yes", "duoforge.online", "--allow", "duoforge.online"}, &out, &errb); code != exitRefused {
		t.Fatalf("blocked host: exit %d %s", code, errb.String())
	}
	// no token anywhere
	t.Setenv("CLASSLOAD_TOKEN", "")
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	g := filepath.Join(dir, "ok.yaml")
	os.WriteFile(g, []byte(yamlFor(srv.URL, 2)), 0o600)
	errb.Reset()
	if code := cmdRun([]string{g, "--workers", urls[0]}, &out, &errb); code != exitUsage || !strings.Contains(errb.String(), "no token") {
		t.Fatalf("no token: exit %d %s", code, errb.String())
	}
	// a worker needs a token too
	if code := cmdWorkerCtx(context.Background(), []string{"--listen", "127.0.0.1:0"}, &out, &errb, nil); code != exitUsage {
		t.Fatalf("worker without token: %d", code)
	}
	// beyond loopback without TLS is refused
	t.Setenv("CLASSLOAD_TOKEN", ctok)
	if code := cmdWorkerCtx(context.Background(), []string{"--listen", "0.0.0.0:0"}, &out, &errb, nil); code != exitRefused {
		t.Fatalf("plain network listen: %d", code)
	}
}

func TestShareFeedersPartitionAndConfine(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "u.csv"), []byte("name\na\nb\nc\nd\ne\nf\n"), 0o600)
	mk := func(file string) *spec.Test {
		return &spec.Test{Feeders: []spec.Feeder{{Name: "u", File: file, Strategy: "queue"}}}
	}
	seen := map[string]int{}
	for i := 0; i < 3; i++ {
		m, err := shareFeeders(mk("u.csv"), dir, i, 3)
		if err != nil {
			t.Fatal(err)
		}
		for {
			r, ok := m["u"].Next(0)
			if !ok {
				break
			}
			seen[r["name"]]++
		}
	}
	if len(seen) != 6 {
		t.Fatalf("%v", seen)
	}
	for k, v := range seen {
		if v != 1 {
			t.Errorf("row %s used %d times", k, v)
		}
	}
	for _, bad := range []string{"../u.csv", "/etc/passwd", "a/../../u.csv"} {
		if _, err := shareFeeders(mk(bad), dir, 0, 3); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := shareFeeders(mk("u.csv"), "", 0, 3); err == nil {
		t.Error("no data dir accepted")
	}
}

func TestWorkerGen(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cmdWorkerGen([]string{"--dir", dir, "--host", "10.0.0.5"}, &out, &errb); code != exitOK {
		t.Fatal(errb.String())
	}
	for _, n := range []string{"token", "cert.pem", "key.pem"} {
		if st, err := os.Stat(filepath.Join(dir, n)); err != nil || st.Size() == 0 {
			t.Errorf("%s: %v", n, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "token")); st.Mode().Perm() != 0o600 {
		t.Errorf("token mode %v", st.Mode())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "token"))
	if strings.Contains(out.String(), strings.TrimSpace(string(b))) {
		t.Error("token printed")
	}
}
