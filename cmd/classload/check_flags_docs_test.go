package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every flag `check --help` prints must be named in docs/reference.md, so a
// new flag cannot ship undocumented. Flag names come from the CLI itself,
// never from a list maintained by hand.
func TestCheckFlagsDocumented(t *testing.T) {
	_, _, help := runCheckCLI("--help")
	b, err := os.ReadFile("../../docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, f := range regexp.MustCompile(`(?m)^  -([a-z0-9-]+)`).FindAllStringSubmatch(help, -1) {
		if !strings.Contains(doc, "--"+f[1]) {
			t.Errorf("check flag --%s is not named in docs/reference.md", f[1])
		}
	}
}
