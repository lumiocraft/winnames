package mock

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestThroughput records how many requests per second the REST mock serves to a
// simple Go client, so the mock is known not to be the bottleneck in a demo.
func TestThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	s := start(t, SuiteOptions{}, REST)
	c := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	var n atomic.Int64
	stop := time.Now().Add(2 * time.Second)
	done := make(chan struct{})
	for i := 0; i < 64; i++ {
		go func() {
			for time.Now().Before(stop) {
				resp, err := c.Get(s.URL(REST) + "/items/5")
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					n.Add(1)
				}
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < 64; i++ {
		<-done
	}
	rps := float64(n.Load()) / 2
	t.Logf("REST mock: %.0f req/s with 64 keep-alive clients on this machine (client and server share the CPU)", rps)
	if rps < 2000 {
		t.Fatalf("mock too slow: %.0f req/s", rps)
	}
}
