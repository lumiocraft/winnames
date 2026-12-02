package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

func sess() *proto.Session { return &proto.Session{Conns: map[string]any{}} }

func TestRedirectToDisallowedHostIsRefused(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://victim.example.net/x", http.StatusFound)
	}))
	defer srv.Close()
	var refused atomic.Int64
	tr := New(Options{KeepAlive: true, OnRefuse: func() { refused.Add(1) },
		AllowHost: func(h string) bool { return strings.HasPrefix(h, "127.0.0.1") }})
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{HTTP: &spec.HTTPStep{Path: "/"}})
	if r.Err == metrics.ErrNone || tr.Refused() != 1 || refused.Load() != 1 {
		t.Fatalf("redirect not refused: err=%v refused=%d callback=%d", r.Err, tr.Refused(), refused.Load())
	}
}

func TestAbsoluteURLToDisallowedHostIsRefused(t *testing.T) {
	tr := New(Options{AllowHost: func(h string) bool { return false }})
	for _, p := range []string{"http://victim.example.net/", "https://duoforge.online/", "//victim.example.net/x"} {
		r := tr.Do(context.Background(), sess(), "http://127.0.0.1:1", spec.Step{HTTP: &spec.HTTPStep{Path: p}})
		if r.Err == metrics.ErrNone {
			t.Errorf("%s was sent", p)
		}
	}
}
