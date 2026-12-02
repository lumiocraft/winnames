package check

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/check/testsrv"
)

func TestHygieneVulnerableAndClean(t *testing.T) {
	v := httptest.NewServer(testsrv.Vulnerable())
	defer v.Close()
	res, err := (Engine{}).Run(context.Background(), opts(t, v.URL, Inputs{Paths: []string{"/", "/files/"}}))
	if err != nil {
		t.Fatal(err)
	}
	f := findingFor(res, "hdr.ratelimit.missing")
	if f == nil || f.Severity != Info {
		t.Errorf("want an info ratelimit finding on the vulnerable server, got %+v", f)
	}
	f = findingFor(res, "exp.robots.sanity")
	if f == nil || f.Severity != Low || !strings.Contains(f.Evidence, "/admin") {
		t.Errorf("want a low robots finding naming /admin, got %+v", f)
	}

	c := httptest.NewServer(testsrv.Clean())
	defer c.Close()
	res, err = (Engine{}).Run(context.Background(), opts(t, c.URL, Inputs{}))
	if err != nil {
		t.Fatal(err)
	}
	if f := findingFor(res, "hdr.ratelimit.missing"); f != nil {
		t.Errorf("clean server flagged for rate-limit headers: %+v", f)
	}
	if f := findingFor(res, "exp.robots.sanity"); f != nil {
		t.Errorf("clean server flagged for robots: %+v", f)
	}
}

func TestRobotsBrokenSitemap(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			fmt.Fprintf(w, "User-agent: *\nSitemap: http://%s/sitemap.xml\n", r.Host)
			return
		}
		w.WriteHeader(404)
	}))
	defer s.Close()
	res, err := (Engine{}).Run(context.Background(), opts(t, s.URL, Inputs{}))
	if err != nil {
		t.Fatal(err)
	}
	f := findingFor(res, "exp.robots.sanity")
	if f == nil || !strings.Contains(f.Evidence, "do not answer") {
		t.Fatalf("want a dead-sitemap finding, got %+v", f)
	}
}

func TestRobotsNeverFetchesAnotherHost(t *testing.T) {
	// The foreign sitemap cannot resolve; if the check tried to fetch it
	// anyway it would come back as a dead-sitemap finding. None is the proof
	// it was skipped before any traffic.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			fmt.Fprintf(w, "User-agent: *\nSitemap: http://example.invalid/sitemap.xml\nSitemap: http://%s/sitemap.xml\n", r.Host)
			return
		}
		if r.URL.Path == "/sitemap.xml" {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<?xml version="1.0"?><urlset></urlset>`)
			return
		}
		w.WriteHeader(404)
	}))
	defer s.Close()
	res, err := (Engine{}).Run(context.Background(), opts(t, s.URL, Inputs{}))
	if err != nil {
		t.Fatal(err)
	}
	if f := findingFor(res, "exp.robots.sanity"); f != nil {
		t.Errorf("same-host sitemap is fine, foreign host must be skipped; want no finding, got %+v", f)
	}
}

func TestRobotsMissingIsClean(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer s.Close()
	res, err := (Engine{}).Run(context.Background(), opts(t, s.URL, Inputs{}))
	if err != nil {
		t.Fatal(err)
	}
	if f := findingFor(res, "exp.robots.sanity"); f != nil {
		t.Errorf("no robots.txt should pass, got %+v", f)
	}
}

func TestAuthChecksSkipMissingEndpoints(t *testing.T) {
	// A site with no login and no API: the auth probes must skip, not report.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer s.Close()
	res, err := (Engine{}).Run(context.Background(), opts(t, s.URL, Inputs{APIPath: "/api", LoginURL: "/login",
		LoginForm: map[string]string{"user": "{user}", "pass": "{password}"}, TestUser: "alice"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"auth.lockout.none", "auth.ratelimit.none", "auth.enum.response"} {
		if f := findingFor(res, id); f != nil {
			t.Errorf("%s fired on a missing endpoint: %+v", id, f)
		}
		found := false
		for _, sk := range res.Skipped {
			if sk.ID == id && strings.Contains(sk.Reason, "wrong --") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s was not skipped with a wrong-endpoint reason: %+v", id, res.Skipped)
		}
	}
}
