package dashboard

// Mid-run clients get the recent event stream replayed, so their charts
// render immediately; a new run starts the buffer over.

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sseReader(t *testing.T, url string) (*bufio.Reader, func()) {
	t.Helper()
	resp, err := http.Get(url + "/events")
	if err != nil {
		t.Fatal(err)
	}
	return bufio.NewReader(resp.Body), func() { resp.Body.Close() }
}

func readLine(t *testing.T, rd *bufio.Reader) string {
	t.Helper()
	ch := make(chan string, 1)
	go func() { l, _ := rd.ReadString('\n'); ch <- l }()
	select {
	case l := <-ch:
		return l
	case <-time.After(3 * time.Second):
		t.Fatal("timeout reading SSE")
		return ""
	}
}

func TestSSEReplaysHistoryEnvelope(t *testing.T) {
	s := New(&fakeCtl{})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	for i := 1; i <= 3; i++ {
		s.Publish(Event{Elapsed: float64(i), State: "running", RPS: float64(i * 10)})
	}
	rd, done := sseReader(t, srv.URL)
	defer done()
	l := readLine(t, rd)
	if !strings.HasPrefix(strings.TrimPrefix(l, "data: "), `{"replay":[`) {
		t.Fatalf("want one replay envelope, got %q", l)
	}
	i1 := strings.Index(l, `"elapsed":1`)
	i2 := strings.Index(l, `"elapsed":2`)
	i3 := strings.Index(l, `"elapsed":3`)
	if i1 < 0 || i2 < i1 || i3 < i2 {
		t.Fatalf("replay out of order: %q", l)
	}
	// Live events after the replay arrive on their own, with no overlap.
	readLine(t, rd) // blank line ending the envelope
	time.Sleep(50 * time.Millisecond)
	s.Publish(Event{Elapsed: 4, State: "running"})
	if l := readLine(t, rd); !strings.Contains(l, `"elapsed":4`) {
		t.Fatalf("live event after replay missing: %q", l)
	}
}

func TestHistoryResetsOnNewRun(t *testing.T) {
	s := New(&fakeCtl{})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	s.Publish(Event{Elapsed: 1, State: "running"})
	s.Publish(Event{Elapsed: 2, State: "running"})
	s.Publish(Event{State: "done"})
	s.Publish(Event{Elapsed: 1, State: "running", RPS: 99})
	rd, done := sseReader(t, srv.URL)
	defer done()
	l := readLine(t, rd)
	if strings.Contains(l, "replay") || !strings.Contains(l, `"rps":99`) {
		t.Fatalf("a new run must start the replay over, got %q", l)
	}
}

func TestHistoryRingCap(t *testing.T) {
	s := New(&fakeCtl{})
	for i := 0; i < histCap+50; i++ {
		s.Publish(Event{Elapsed: float64(i), State: "running"})
	}
	s.mu.Lock()
	n := len(s.hist)
	s.mu.Unlock()
	if n != histCap {
		t.Fatalf("history %d, want the %d cap", n, histCap)
	}
}
