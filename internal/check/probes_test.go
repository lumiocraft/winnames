package check

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// probeSession builds a session against base, seeds one finding and runs one
// probe on it, the way the agent loop does.
func probeSession(t *testing.T, base, probeID string, f Finding) (Verdict, bool, Finding) {
	t.Helper()
	s, err := Engine{}.NewSession(context.Background(), opts(t, base, Inputs{Paths: []string{"/"}}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.res.Findings = append(s.res.Findings, f)
	v, ran, _ := s.RunProbe(context.Background(), probeID, f.ID)
	return v, ran, s.res.Findings[len(s.res.Findings)-1]
}

// Every finding the repeat probe claims to verify must get a real verdict,
// never a panic from a menu/map drift.
func TestProbeRepeatPathCoversWholeMenu(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s.Close()
	p := ProbeByID("probe.repeat-path")
	if p == nil {
		t.Fatal("probe.repeat-path missing from the menu")
	}
	for _, id := range p.For {
		v, ran, _ := probeSession(t, s.URL, "probe.repeat-path", Finding{ID: id, Severity: Low, Confidence: Likely})
		if !ran {
			t.Errorf("%s: probe did not run", id)
		}
		switch v {
		case ProbeConfirmed, ProbeNotReproduced, ProbeInconclusive:
		default:
			t.Errorf("%s: bad verdict %q", id, v)
		}
	}
}

// hdr.cache.sensitive fires on a present-but-weak Cache-Control too. The
// probe must apply the check's real judge: a weak header is still the
// finding, not a contradiction.
func TestProbeRepeatCacheSensitiveWeakHeader(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s.Close()
	v, ran, f := probeSession(t, s.URL, "probe.repeat-path", Finding{ID: "hdr.cache.sensitive", Severity: Low, Confidence: Likely})
	if !ran {
		t.Fatal("probe did not run")
	}
	if v != ProbeConfirmed {
		t.Errorf("weak Cache-Control judged %q, want confirmed", v)
	}
	if f.Verified != "reproduced" {
		t.Errorf("hdr.* verdict label: %q, want reproduced", f.Verified)
	}
	if f.Confidence != Certain {
		t.Errorf("confidence: %q, want certain", f.Confidence)
	}
}

// A Cache-Control that starts honouring no-store is a real not-reproduced.
func TestProbeRepeatCacheSensitiveFixed(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s.Close()
	v, _, f := probeSession(t, s.URL, "probe.repeat-path", Finding{ID: "hdr.cache.sensitive", Severity: Low, Confidence: Likely})
	if v != ProbeNotReproduced {
		t.Errorf("no-store judged %q, want not-reproduced", v)
	}
	if f.Verified != "not-reproduced" || f.Confidence != Likely {
		t.Errorf("contradiction changed the finding: %+v", f)
	}
}

// A probe path that fails (connection error, not a clean response) is
// inconclusive and changes nothing on the finding.
func TestProbeUnreachableIsInconclusive(t *testing.T) {
	// First request (session reachability) succeeds, later ones get a reset.
	var n atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) > 1 {
			if hj, ok := w.(http.Hijacker); ok {
				c, _, err := hj.Hijack()
				if err == nil {
					c.Close()
				}
				return
			}
		}
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	base := s.URL
	defer s.Close()
	f0 := Finding{ID: "hdr.nosniff.missing", Severity: Low, Confidence: Likely, Evidence: "original"}
	v, ran, f := probeSession(t, base, "probe.repeat-path", f0)
	if !ran {
		t.Fatal("probe did not run")
	}
	if v != ProbeInconclusive {
		t.Errorf("dead target judged %q, want inconclusive", v)
	}
	if f.Verified != "" || f.Evidence != "original" {
		t.Errorf("inconclusive verdict touched the finding: %+v", f)
	}
}
