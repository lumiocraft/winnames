package main

import (
	"bytes"
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"

	"github.com/lumiocraft/classload/internal/mock"
)

func TestMockWritesUsableClientPKI(t *testing.T) {
	m, err := mock.NewTLSMaterial()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "pki")
	if err := writeMTLSFiles(dir, m); err != nil {
		t.Fatal(err)
	}
	if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.pem"), filepath.Join(dir, "client.key")); err != nil {
		t.Fatalf("client pair does not load: %v", err)
	}
	for _, n := range []string{"ca.pem", "client.pem", "client.key"} {
		st, err := os.Stat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", n, st.Mode().Perm())
		}
	}
}

func TestMockPKIFlagNeedsTLS(t *testing.T) {
	var out, errb bytes.Buffer
	if code := cmdMock([]string{"--mtls-write-dir", t.TempDir()}, &out, &errb); code != exitUsage {
		t.Fatalf("exit %d, want %d (%s)", code, exitUsage, errb.String())
	}
}

func TestMockPKIReplacesExistingFilesAndSymlinks(t *testing.T) {
	m, err := mock.NewTLSMaterial()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "client.key"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "ca.pem")); err != nil {
		t.Skip("no symlinks here")
	}
	if err := writeMTLSFiles(dir, m); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(dir, "client.key")); st.Mode().Perm() != 0o600 {
		t.Errorf("client.key mode %v, want 0600", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Errorf("a symlink target was overwritten: %q", b)
	}
}
