// Package templates is the scenario template library: ready-to-run test files
// (login, checkout, REST CRUD, WebSocket chat, spike, soak, stress, breakpoint)
// that only ever target the built-in local mock (`classload mock`).
// `classload init <name>` writes one of them, plus its data files, to disk.
package templates

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed library
var library embed.FS

// Info describes one template.
type Info struct {
	Name        string // file name without .yaml, e.g. "login"
	Description string // first comment line of the file
}

// Names returns the template names in alphabetical order.
func Names() []string {
	entries, _ := fs.ReadDir(library, "library")
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			out = append(out, strings.TrimSuffix(e.Name(), ".yaml"))
		}
	}
	sort.Strings(out)
	return out
}

// List returns name and one-line description for every template.
func List() []Info {
	var out []Info
	for _, n := range Names() {
		b, _ := Get(n)
		desc := ""
		if i := strings.Index(string(b), "\n"); i > 0 {
			desc = strings.TrimSpace(strings.TrimPrefix(string(b)[:i], "#"))
		}
		out = append(out, Info{Name: n, Description: desc})
	}
	return out
}

// Get returns the YAML of one template.
func Get(name string) ([]byte, error) {
	b, err := library.ReadFile(path.Join("library", name+".yaml"))
	if err != nil {
		return nil, fmt.Errorf("no template named %q (have: %s)", name, strings.Join(Names(), ", "))
	}
	return b, nil
}

// Files returns every file a template needs, keyed by relative path:
// the YAML itself plus the shared data files it references.
func Files(name string) (map[string][]byte, error) {
	y, err := Get(name)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{name + ".yaml": y}
	data, _ := fs.ReadDir(library, "library/data")
	for _, d := range data {
		if strings.Contains(string(y), "data/"+d.Name()) {
			b, _ := library.ReadFile(path.Join("library/data", d.Name()))
			out["data/"+d.Name()] = b
		}
	}
	return out, nil
}
