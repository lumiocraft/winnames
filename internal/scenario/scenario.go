// Package scenario loads tests from YAML or JSON files into spec.Test,
// expands presets (spike, soak, stress, breakpoint) into stages and validates
// the result. Unknown keys are errors, so a misspelt or forbidden key (for
// example a cap in the test file) is never silently ignored.
//
// Besides loading, the package holds the pure helpers of the scripting layer:
// {{template}} rendering (template.go), value extraction (extract.go), checks
// (check.go), think-time sampling (think.go), feeder files (feeder.go) and the
// full validator (validate.go). None of them sends traffic.
package scenario

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lumiocraft/classload/internal/spec"
)

// MaxFileBytes caps a test file; a bigger one is almost certainly a mistake.
const MaxFileBytes = 8 << 20

// Load reads a test definition. The format comes from the file name (.json is
// JSON, anything else YAML). For YAML, ${NAME} and ${NAME:-default} are
// replaced from the environment first; a missing variable without a default is
// an error that names it. Load then fills defaults, expands presets and
// validates. All problems are reported together, one per line.
func Load(name string, r io.Reader) (*spec.Test, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%s: file is larger than %d MB", name, MaxFileBytes>>20)
	}
	var t spec.Test
	if strings.EqualFold(filepath.Ext(name), ".json") {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		err = dec.Decode(&t)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	} else if err = decodeYAML(data, &t); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	t.BaseDir = filepath.Dir(name)
	ApplyDefaults(&t)
	normalizeAggs(&t)
	if err := ExpandPresets(&t); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := expandIncludes(&t); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if errs := Validate(&t); len(errs) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %d problem(s)", name, len(errs))
		for _, e := range errs {
			b.WriteString("\n  - " + e.Error())
		}
		return nil, errors.New(b.String())
	}
	return &t, nil
}

// LoadFile opens path and calls Load; feeder files are found next to it.
func LoadFile(path string) (*spec.Test, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Load(path, f)
}

func decodeYAML(data []byte, t *spec.Test) error {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return errors.New(cleanYAMLErr(err))
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return errors.New("the file is empty")
	}
	var problems []string
	// The auth block keeps its ${NAME} placeholders: they are resolved by the
	// process that sends the requests (httpx), so a coordinator never reads a
	// secret from its own environment and ships it to workers.
	keep := map[*yaml.Node]bool{}
	if r := root.Content[0]; r.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(r.Content); i += 2 {
			if r.Content[i].Value == "auth" {
				walk(r.Content[i+1], func(n *yaml.Node) { keep[n] = true })
			}
		}
	}
	walk(root.Content[0], func(n *yaml.Node) {
		if keep[n] || n.Kind != yaml.ScalarNode || !strings.Contains(n.Value, "${") {
			return
		}
		v, missing := expandEnv(n.Value)
		for _, m := range missing {
			problems = append(problems, fmt.Sprintf("line %d: environment variable %s is not set (use ${%s:-default} to give it a default)", n.Line, m, m))
		}
		n.Value = v
		n.Tag = "!!str"
	})
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	buf, err := yaml.Marshal(&root)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(buf))
	dec.KnownFields(true)
	if err := dec.Decode(t); err != nil {
		return errors.New(cleanYAMLErr(err))
	}
	return nil
}

// Encode writes a test as YAML (importers use it to produce scenario files).
func Encode(t *spec.Test) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(t); err != nil {
		return nil, err
	}
	return b.Bytes(), e.Close()
}

func walk(n *yaml.Node, f func(*yaml.Node)) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			walk(n.Content[i+1], f)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			walk(c, f)
		}
	case yaml.AliasNode:
		// the anchored node is walked where it is defined
	default:
		f(n)
	}
}

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

func expandEnv(s string) (string, []string) {
	var missing []string
	out := envRe.ReplaceAllStringFunc(s, func(m string) string {
		g := envRe.FindStringSubmatch(m)
		if v, ok := os.LookupEnv(g[1]); ok {
			return v
		}
		if g[2] != "" {
			return g[3]
		}
		missing = append(missing, g[1])
		return m
	})
	return out, missing
}

var yamlLine = regexp.MustCompile(`^yaml: (unmarshal errors:\s*)?`)

func cleanYAMLErr(err error) string {
	s := yamlLine.ReplaceAllString(err.Error(), "")
	s = strings.ReplaceAll(s, "\n  ", "; ")
	s = strings.ReplaceAll(s, "into spec.", "into ")
	s = strings.Replace(s, "not found in type", "is not a known setting of", 1)
	return strings.TrimSpace(s)
}

// ApplyDefaults fills in what a file may leave out. It never invents a target
// or a workload size.
func ApplyDefaults(t *spec.Test) {
	for i := range t.Scenarios {
		sc := &t.Scenarios[i]
		follower := spec.IsWeightedFollower(t, i) // shares the leader's workload, has none of its own
		if sc.Workload.Model == "" && !follower {
			sc.Workload.Model = "closed"
		}
		if sc.Workload.Model == "open" && sc.Workload.TimeUnit == 0 {
			sc.Workload.TimeUnit = spec.Duration(time.Second)
		}
		for j := range sc.Steps {
			st := &sc.Steps[j]
			if st.Protocol == "" {
				switch {
				case st.WS != nil:
					st.Protocol = "ws"
				case st.GraphQL != nil:
					st.Protocol = "graphql"
				case st.GRPC != nil:
					st.Protocol = "grpc"
				default:
					st.Protocol = "http"
				}
			}
			if st.HTTP != nil {
				st.HTTP.Method = strings.ToUpper(st.HTTP.Method)
				if st.HTTP.Method == "" {
					st.HTTP.Method = "GET"
				}
			}
		}
	}
	for i := range t.Feeders {
		f := &t.Feeders[i]
		if f.Format == "" {
			if strings.EqualFold(filepath.Ext(f.File), ".json") {
				f.Format = "json"
			} else {
				f.Format = "csv"
			}
		}
		if f.Strategy == "" {
			f.Strategy = "circular"
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for s := range m {
		k = append(k, s)
	}
	sort.Strings(k)
	return k
}

// NormalizeAgg accepts both p95 and p(95) (and p(99.9) / p999) and returns the
// short form used by the engine: p50, p90, p95, p99, p999.
func NormalizeAgg(a string) string {
	a = strings.TrimSpace(a)
	if strings.HasPrefix(a, "p(") && strings.HasSuffix(a, ")") {
		a = "p" + strings.ReplaceAll(a[2:len(a)-1], ".", "")
	}
	if a == "med" {
		a = "p50"
	}
	return a
}

func normalizeAggs(t *spec.Test) {
	for i := range t.Thresholds {
		t.Thresholds[i].Agg = NormalizeAgg(t.Thresholds[i].Agg)
	}
}
