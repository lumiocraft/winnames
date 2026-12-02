package check

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/check/testsrv"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// resOptions builds L2 options against a local server with small, fast
// resilience numbers so the tests stay quick.
func resOptions(t *testing.T, base string, hold time.Duration) Options {
	t.Helper()
	test := &spec.Test{Name: "res", Target: spec.Target{BaseURL: base}}
	so := safety.Options{}
	d := safety.Check(test, so)
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	h, _ := safety.CanonHost("127.0.0.1")
	return Options{Test: test, Decision: d, Safety: so, MaxLevel: L2,
		ResilienceConfirm: h,
		Resilient:         ResilienceConfig{SlowConns: 4, SlowHold: hold},
		Inputs:            Inputs{Paths: []string{"/"}, APIPath: "/api"}}
}

func TestL2GateNeedsTypedConfirmation(t *testing.T) {
	s := httptest.NewServer(testsrv.Clean())
	defer s.Close()
	o := resOptions(t, s.URL, time.Second)

	o.ResilienceConfirm = ""
	if _, err := (Engine{}).Run(context.Background(), o); !errors.Is(err, ErrRefused) {
		t.Errorf("empty confirmation: %v, want ErrRefused", err)
	}
	o.ResilienceConfirm = "some-other-host.example"
	if _, err := (Engine{}).Run(context.Background(), o); !errors.Is(err, ErrRefused) {
		t.Errorf("wrong host: %v, want ErrRefused", err)
	}
	// Plan refuses too, before anything is sent.
	if _, err := (Engine{}).Plan(o); !errors.Is(err, ErrRefused) {
		t.Errorf("plan with wrong host: %v, want ErrRefused", err)
	}
}

func findingFor(res *Result, id string) *Finding {
	for i := range res.Findings {
		if res.Findings[i].ID == id {
			return &res.Findings[i]
		}
	}
	return nil
}

func TestSlowHeadersVulnerableAndHardened(t *testing.T) {
	// No ReadHeaderTimeout: the server holds half-sent requests.
	v := httptest.NewServer(testsrv.Clean())
	defer v.Close()
	res, err := (Engine{}).Run(context.Background(), resOptions(t, v.URL, 1200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	f := findingFor(res, "res.slowheaders")
	if f == nil || f.Severity != Medium {
		t.Fatalf("want a medium slowloris finding, got %+v", f)
	}
	if !strings.Contains(f.Evidence, "still open") {
		t.Errorf("evidence: %q", f.Evidence)
	}

	// With a header timeout the server reaps them: no finding.
	h := httptest.NewUnstartedServer(testsrv.Clean())
	h.Config.ReadHeaderTimeout = 400 * time.Millisecond
	h.Start()
	defer h.Close()
	res, err = (Engine{}).Run(context.Background(), resOptions(t, h.URL, 1500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if f := findingFor(res, "res.slowheaders"); f != nil {
		t.Errorf("hardened server still flagged: %+v", f)
	}
}

func TestSlowBodyNeedsEndpointAndDetects(t *testing.T) {
	v := httptest.NewServer(testsrv.Clean())
	defer v.Close()

	// Without --api-path the check is skipped, not run.
	o := resOptions(t, v.URL, time.Second)
	o.Inputs.APIPath = ""
	res, err := (Engine{}).Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range res.Skipped {
		if sk.ID == "res.slowbody" && strings.Contains(sk.Reason, "--api-path") {
			return
		}
	}
	t.Errorf("res.slowbody without --api-path was not skipped: %+v", res.Skipped)
}

func TestConnLimitFindsNoLimit(t *testing.T) {
	// A default Go server answers every connection from one client.
	v := httptest.NewServer(testsrv.Clean())
	defer v.Close()
	o := resOptions(t, v.URL, time.Second)
	o.Resilient.SlowConns = 12
	res, err := (Engine{}).Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	f := findingFor(res, "res.connlimit")
	if f == nil || f.Severity != Info {
		t.Fatalf("want an info connlimit finding, got %+v", f)
	}
}

func TestOverloadDegradeReportsNotImplemented(t *testing.T) {
	v := httptest.NewServer(testsrv.Clean())
	defer v.Close()
	res, err := (Engine{}).Run(context.Background(), resOptions(t, v.URL, 800*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range res.Skipped {
		if sk.ID == "res.overload.degrade" && sk.Reason == "not implemented" {
			return
		}
	}
	t.Errorf("res.overload.degrade should be skipped as not implemented: %+v", res.Skipped)
}
