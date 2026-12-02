package scenario

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/lumiocraft/classload/internal/spec"
)

// Limits on include expansion. They keep a hostile or broken file from
// reading a lot of data or building a huge test.
const (
	maxIncludeDepth = 5
	maxIncludeBytes = 1 << 20
	maxIncludeSteps = 10000
)

type includer struct {
	root  string // Test.BaseDir
	steps int
}

// expandIncludes replaces every step that has `include: file.yaml` by the
// steps in that file. Paths are relative to the file that names them, must
// stay inside the test file's directory, and may nest up to maxIncludeDepth
// levels. A file that includes itself, directly or not, is an error.
func expandIncludes(t *spec.Test) error {
	base := t.BaseDir
	if base == "" {
		base = "."
	}
	root, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	in := &includer{root: root}
	if t.Setup, err = in.expand(t.Setup, root, nil); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if t.Teardown, err = in.expand(t.Teardown, root, nil); err != nil {
		return fmt.Errorf("teardown: %w", err)
	}
	for i := range t.Scenarios {
		if t.Scenarios[i].Steps, err = in.expand(t.Scenarios[i].Steps, root, nil); err != nil {
			return fmt.Errorf("scenario %s: %w", t.Scenarios[i].Name, err)
		}
	}
	return nil
}

func (in *includer) expand(steps []spec.Step, dir string, stack []string) ([]spec.Step, error) {
	rel, err := filepath.Rel(in.root, dir)
	if err != nil {
		return nil, err
	}
	var out []spec.Step
	for _, st := range steps {
		if st.Include == "" {
			// file paths in a step are relative to the file that holds it:
			// rebase once, here, so nested includes are not rebased twice
			if rel != "." {
				rebase(&st, rel)
			}
			out = append(out, st)
			in.steps++
			if in.steps > maxIncludeSteps {
				return nil, fmt.Errorf("more than %d steps after includes", maxIncludeSteps)
			}
			continue
		}
		if st.HTTP != nil || st.WS != nil || len(st.Extract) > 0 || len(st.Checks) > 0 || st.Think != nil || len(st.Record) > 0 {
			return nil, fmt.Errorf("step %q: include must stand alone (only name and group may be set next to it)", st.Name)
		}
		if len(stack) >= maxIncludeDepth {
			return nil, fmt.Errorf("include %q: nested more than %d levels deep", st.Include, maxIncludeDepth)
		}
		// resolve relative to the including file but inside the root directory
		full, err := spec.ResolvePath(in.root, filepath.ToSlash(filepath.Join(rel, st.Include)))
		if err != nil {
			return nil, fmt.Errorf("include %q: %w", st.Include, err)
		}
		for _, s := range stack {
			if s == full {
				return nil, fmt.Errorf("include %q includes itself (cycle)", st.Include)
			}
		}
		sub, err := readStepFile(full)
		if err != nil {
			return nil, fmt.Errorf("include %q: %w", st.Include, err)
		}
		subDir := filepath.Dir(full)
		sub, err = in.expand(sub, subDir, append(append([]string{}, stack...), full))
		if err != nil {
			return nil, err
		}
		for i := range sub {
			if sub[i].Group == "" {
				sub[i].Group = st.Group
			}
		}
		out = append(out, sub...)
		if in.steps += len(sub); in.steps > maxIncludeSteps {
			return nil, fmt.Errorf("more than %d steps after includes", maxIncludeSteps)
		}
	}
	return out, nil
}

func rebase(st *spec.Step, rel string) {
	if st.HTTP == nil {
		return
	}
	h := *st.HTTP
	if h.BodyFile != "" {
		h.BodyFile = filepath.ToSlash(filepath.Join(rel, h.BodyFile))
	}
	if len(h.Multipart) > 0 {
		parts := make([]spec.Part, len(h.Multipart))
		copy(parts, h.Multipart)
		for i := range parts {
			if parts[i].File != "" {
				parts[i].File = filepath.ToSlash(filepath.Join(rel, parts[i].File))
			}
		}
		h.Multipart = parts
	}
	st.HTTP = &h
}

func readStepFile(path string) ([]spec.Step, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxIncludeBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIncludeBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", maxIncludeBytes)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if len(root.Content) == 0 {
		return nil, fmt.Errorf("file is empty")
	}
	node := root.Content[0]
	var steps []spec.Step
	decode := func(n *yaml.Node) error {
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		if err := enc.Encode(n); err != nil {
			return err
		}
		enc.Close()
		dec := yaml.NewDecoder(&buf)
		dec.KnownFields(true)
		return dec.Decode(&steps)
	}
	switch node.Kind {
	case yaml.SequenceNode:
		if err := decode(node); err != nil {
			return nil, err
		}
	case yaml.MappingNode:
		if len(node.Content) != 2 || node.Content[0].Value != "steps" {
			return nil, fmt.Errorf("an include file is a list of steps, or a map with only a steps key")
		}
		if err := decode(node.Content[1]); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("an include file is a list of steps")
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("the file has no steps")
	}
	return steps, nil
}
