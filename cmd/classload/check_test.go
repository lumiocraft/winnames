package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lumiocraft/classload/internal/check/testsrv"
)

func runCheckCLI(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := cmdCheck(args, &o, &e)
	return code, o.String(), e.String()
}

var vulnFlags = []string{"--path", "/", "--path", "/files/", "--api-path", "/api", "--login-url", "/login", "--login-field", "user={user}",
	"--login-field", "pass={password}", "--test-user", "alice", "--redirect-url", "/go"}

func TestCheckCLIExitCodes(t *testing.T) {
	v := httptest.NewServer(testsrv.Vulnerable())
	defer v.Close()
	c := httptest.NewServer(testsrv.Clean())
	defer c.Close()

	dir := t.TempDir()
	args := append([]string{v.URL, "--format", "json,html,junit,sarif", "--out", dir}, vulnFlags...)
	code, out, errs := runCheckCLI(args...)
	if code != exitFindings || exitFindings != 6 {
		t.Fatalf("vulnerable: exit %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "exp.files.well-known") {
		t.Errorf("summary lacks findings:\n%s", out)
	}
	for _, f := range []string{"check.json", "check.html", "check.junit.xml", "check.sarif"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Size() < 100 {
			t.Errorf("report %s: %v", f, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "check.json"))
	var anyJSON map[string]any
	if json.Unmarshal(b, &anyJSON) != nil {
		t.Error("check.json is not JSON")
	}
	// --fail-on above everything in a clean run
	code, out, errs = runCheckCLI(c.URL, "--path", "/", "--api-path", "/api", "--redirect-url", "/go")
	if code != exitOK {
		t.Fatalf("clean: exit %d\n%s\n%s", code, out, errs)
	}
	// --fail-on critical: the vulnerable server has no critical finding
	code, _, _ = runCheckCLI(append([]string{v.URL, "--fail-on", "critical", "--quiet"}, vulnFlags...)...)
	if code != exitOK {
		t.Fatalf("fail-on critical: exit %d", code)
	}
}

func TestCheckCLIRefusals(t *testing.T) {
	cases := []struct {
		args []string
		code int
	}{
		{[]string{"https://duoforge.online"}, exitRefused},
		{[]string{"https://duoforge.online", "--i-own-this", "--yes", "duoforge.online:443", "--allow", "duoforge.online"}, exitRefused},
		{[]string{"https://example.test"}, exitRefused},
		{[]string{"https://example.test", "--i-own-this"}, exitRefused},
		{[]string{"https://example.test", "--i-own-this", "--yes", "example.test:443"}, exitRefused},           // no allowlist
		{[]string{"http://127.0.0.1:1", "--level", "L2"}, exitUsage},                                           // L2 needs --resilience
		{[]string{"http://127.0.0.1:1", "--resilience"}, exitRefused},                                          // no typed confirmation
		{[]string{"http://127.0.0.1:1", "--resilience", "--resilience-confirm", "other.example"}, exitRefused}, // wrong host
		{[]string{"http://127.0.0.1:1", "--level", "L9"}, exitUsage},
		{[]string{"ftp://x"}, exitUsage},
		{[]string{}, exitUsage},
		{[]string{"http://127.0.0.1:1", "--format", "pdf"}, exitUsage},
		{[]string{"http://127.0.0.1:1", "--fail-on", "bad"}, exitUsage},
	}
	for _, tc := range cases {
		if code, _, errs := runCheckCLI(tc.args...); code != tc.code {
			t.Errorf("%v: exit %d, want %d (%s)", tc.args, code, tc.code, errs)
		}
	}
}

func TestCheckCLIUnreachableAndDryRun(t *testing.T) {
	var hits atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer s.Close()
	code, out, _ := runCheckCLI(append([]string{s.URL, "--dry-run"}, vulnFlags...)...)
	if code != exitOK || hits.Load() != 0 || !strings.Contains(out, "nothing sent") || !strings.Contains(out, "exp.files.well-known") {
		t.Fatalf("dry-run: exit %d hits %d\n%s", code, hits.Load(), out)
	}
	// --agent --dry-run also sends nothing, and says probes may follow.
	code, out, _ = runCheckCLI(append([]string{s.URL, "--agent", "--dry-run"}, vulnFlags...)...)
	if code != exitOK || hits.Load() != 0 || !strings.Contains(out, "verification probes") {
		t.Fatalf("agent dry-run: exit %d hits %d\n%s", code, hits.Load(), out)
	}
	s.Close()
	if code, _, _ := runCheckCLI(s.URL); code != exitFailed {
		t.Fatalf("unreachable target: exit %d", code)
	}
}

func TestCheckCLISmartAndAINoKey(t *testing.T) {
	v := httptest.NewServer(testsrv.Vulnerable())
	defer v.Close()

	// A plain run never mentions the assist layer.
	plainCode, plainOut, _ := runCheckCLI(append([]string{v.URL}, vulnFlags...)...)
	for _, bad := range []string{"assist:", "how findings combine", "ai note:"} {
		if strings.Contains(plainOut, bad) {
			t.Errorf("plain run contains assist output %q", bad)
		}
	}

	// --ai without any key runs in rules mode and says so on stderr.
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GROQ_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	code, out, errs := runCheckCLI(append([]string{v.URL, "--ai"}, vulnFlags...)...)
	if code != plainCode {
		t.Errorf("--ai without keys: exit %d, plain run %d", code, plainCode)
	}
	if !strings.Contains(errs, "running in local rules mode") {
		t.Errorf("--ai without keys: no fallback note on stderr:\n%s", errs)
	}
	if !strings.Contains(out, "assist: rules mode") || !strings.Contains(out, "sent: nothing: rules only") {
		t.Errorf("--ai without keys: output does not record rules mode:\n%s", out)
	}

	// --smart: rules mode, notes and chains are printed, cleaned.
	code, smartOut, _ := runCheckCLI(append([]string{v.URL, "--smart"}, vulnFlags...)...)
	if code != plainCode {
		t.Errorf("--smart: exit %d, plain run %d", code, plainCode)
	}
	if !strings.Contains(smartOut, "assist: rules mode") || !strings.Contains(smartOut, "how findings combine:") {
		t.Errorf("--smart: expected notes and chains:\n%s", smartOut)
	}
	if strings.Contains(smartOut, "\x1b[") {
		t.Error("--smart: control characters in terminal output")
	}

	// --dry-run works with --ai and sends nothing.
	code, out, _ = runCheckCLI(append([]string{v.URL, "--ai", "--dry-run"}, vulnFlags...)...)
	if code != exitOK || !strings.Contains(out, "dry run") {
		t.Errorf("--ai --dry-run: exit %d\n%s", code, out)
	}
}

func TestBuildAIRouter(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	var e bytes.Buffer
	if r := buildAIRouter(&e, nil, env(nil)); r != nil {
		t.Error("no keys: want nil router")
	}
	e.Reset()
	if r := buildAIRouter(&e, nil, env(map[string]string{"GROQ_API_KEY": "k"})); r != nil {
		t.Error("key without a model: want nil router")
	}
	if !strings.Contains(e.String(), "no model configured") {
		t.Errorf("key without model: no skip note: %q", e.String())
	}
	e.Reset()
	if r := buildAIRouter(&e, []string{"openrouter=some-billed-model"}, env(map[string]string{"OPENROUTER_API_KEY": "k"})); r != nil {
		t.Error("a billed openrouter model must be refused")
	}
	if !strings.Contains(e.String(), ":free") {
		t.Errorf("billed model: no refusal note: %q", e.String())
	}
	e.Reset()
	r := buildAIRouter(&e, nil, env(map[string]string{"GROQ_API_KEY": "secret-key-123", "CLASSLOAD_AI_MODEL_GROQ": "some-free-model"}))
	if r == nil {
		t.Fatal("key plus model should build a router")
	}
	if strings.Contains(e.String(), "secret-key-123") {
		t.Error("the key was printed")
	}
}
