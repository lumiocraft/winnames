package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The reference must not list a command as missing when the CLI wires it.
func TestReferenceNotInCLIListIsTrue(t *testing.T) {
	b, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "Not in the CLI:") {
			line = l
			break
		}
	}
	if line == "" {
		t.Skip("no 'Not in the CLI:' line in docs/reference.md")
	}
	// Commands come first, before the "and ..." clause about reports (which
	// mentions run and gate only to say what they do not write).
	if i := strings.Index(line, " and "); i > 0 {
		line = line[:i]
	}
	have := map[string]bool{}
	for _, c := range commands {
		have[c] = true
	}
	for _, m := range regexp.MustCompile("`([a-z][a-z-]*)`").FindAllStringSubmatch(line, -1) {
		if have[m[1]] {
			t.Errorf("docs/reference.md says %q is not in the CLI, but it is a wired command", m[1])
		}
	}
}
