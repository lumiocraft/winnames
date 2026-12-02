package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runImport(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := cmdImport(args, &out, &errb, strings.NewReader(stdin))
	return code, out.String(), errb.String()
}

func TestImportRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"curl", "-", "--base-url", "https://duoforge.online"},
		{"curl", "--base-url", "https://x.duoforge.online", "-"},
	} {
		if code, out, _ := runImport(t, "curl http://localhost/x", args...); code != exitRefused || out != "" {
			t.Errorf("%v: code %d out %q", args, code, out)
		}
	}
	if code, _, _ := runImport(t, "curl https://duoforge.online/x", "curl", "-"); code != exitRefused {
		t.Errorf("literal excluded url: %d", code)
	}
	if code, _, _ := runImport(t, "curl http://localhost/x", "curl", "-", "extra"); code != exitUsage {
		t.Errorf("extra arg must be a usage error, got %d", code)
	}
	if code, _, _ := runImport(t, "x", "soap", "-"); code != exitUsage {
		t.Errorf("unknown format: %d", code)
	}
}

func TestImportWritesFileOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.yaml")
	if code, _, e := runImport(t, "curl http://localhost:9/x -H 'Authorization: Bearer topsecret'", "curl", "-", "--out", p); code != exitOK {
		t.Fatalf("code %d %s", code, e)
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "topsecret") || !strings.Contains(string(b), "{{AUTH_TOKEN}}") {
		t.Errorf("secret handling wrong:\n%s", b)
	}
	if code, _, _ := runImport(t, "curl http://localhost:9/x", "curl", "-", "--out", p); code != exitUsage {
		t.Errorf("existing file must not be overwritten, got %d", code)
	}
	if code, _, _ := runImport(t, "curl http://localhost:9/x", "curl", "-", "--out", p, "--force"); code != exitOK {
		t.Errorf("force failed")
	}
}

func TestRecordRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"--target", "https://duoforge.online", "--out", filepath.Join(t.TempDir(), "a.har")},
		{"--target", "http://localhost:1", "--listen", "0.0.0.0:9", "--out", filepath.Join(t.TempDir(), "a.har")},
		{"--target", "https://api.example.test", "--out", filepath.Join(t.TempDir(), "a.har")},
	} {
		var o, e bytes.Buffer
		if code := cmdRecord(args, &o, &e); code != exitRefused {
			t.Errorf("%v: want refused, got %d (%s)", args, code, e.String())
		}
	}
}
