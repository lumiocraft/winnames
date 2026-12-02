package scenario

import (
	"strings"
	"testing"
)

const base = "name: t\ntarget: {base_url: \"http://127.0.0.1:1\"}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 2, duration: 5s}\n    steps: [{name: a, http: {path: /}}]\n"

func TestLoadRejectsUnknownKey(t *testing.T) {
	_, err := Load("t.yaml", strings.NewReader(strings.Replace(base, "vus: 2", "max_vus: 2", 1)))
	if err == nil {
		t.Fatal("max_vus must be rejected")
	}
}

func TestNormalizeAgg(t *testing.T) {
	for in, want := range map[string]string{"p(95)": "p95", "p95": "p95", "p(99.9)": "p999", "med": "p50"} {
		if got := NormalizeAgg(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestLoadOK(t *testing.T) {
	if _, err := Load("t.yaml", strings.NewReader(base)); err != nil {
		t.Fatal(err)
	}
}

func TestUndefinedPlaceholderRefused(t *testing.T) {
	y := strings.Replace(base, "path: /", "path: \"/u/{{feeder.u.name}}\"", 1)
	if _, err := Load("t.yaml", strings.NewReader(y)); err == nil || !strings.Contains(err.Error(), "is not defined") {
		t.Fatalf("want undefined placeholder error, got %v", err)
	}
	ok := strings.Replace(base, "path: /", "path: \"/u/{{uuid}}\"", 1)
	if _, err := Load("t.yaml", strings.NewReader(ok)); err != nil {
		t.Fatal(err)
	}
}

func TestAuthPlaceholdersStayUnexpanded(t *testing.T) {
	t.Setenv("CL_TOKEN_X", "s3cret-value")
	y := base + "auth:\n  kind: bearer\n  token: ${CL_TOKEN_X}\n"
	tt, err := Load("a.yaml", strings.NewReader(y))
	if err != nil {
		t.Fatal(err)
	}
	if tt.Auth == nil || tt.Auth.Token != "${CL_TOKEN_X}" {
		t.Fatalf("auth token must stay a placeholder, got %+v", tt.Auth)
	}
}
