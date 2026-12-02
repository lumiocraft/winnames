package spec

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ResolvePath joins a path from a test file with the test's directory and
// refuses anything that leaves that directory (absolute paths, "..", and
// symlinks that point outside). base is Test.BaseDir.
func ResolvePath(base, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("empty path")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || (len(rel) > 1 && rel[1] == ':') {
		return "", fmt.Errorf("path %q must be relative to the test file", rel)
	}
	if base == "" {
		base = "."
	}
	root, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if r, err := filepath.EvalSymlinks(full); err == nil {
		full = r
	} // a missing file is reported by the caller when it opens it
	back, err := filepath.Rel(root, full)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q leaves the test file's directory", rel)
	}
	return full, nil
}
