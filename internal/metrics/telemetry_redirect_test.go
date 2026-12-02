package metrics

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestTelemetryDoesNotFollowRedirects(t *testing.T) {
	var hit atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	tel := NewTelemetry("t", "", srv.URL)
	resp, err := tel.client.Post(srv.URL, "application/json", nil)
	if err == nil {
		resp.Body.Close()
	}
	if hit.Load() != 0 {
		t.Fatal("the redirect target was contacted")
	}
}
