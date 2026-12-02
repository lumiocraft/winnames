package main

import (
	"os"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

func isTTY(f any) bool {
	file, ok := f.(*os.File)
	if !ok {
		return false
	}
	st, err := file.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func lineStart(tty bool) string {
	if tty {
		return "\r"
	}
	return ""
}

func lineEnd(tty bool) string {
	if tty {
		return "   "
	}
	return "\n"
}

// loadFeeders loads the test's feeder files with the scenario package's
// loader (size cap, path containment, strategy check).
func loadFeeders(t *spec.Test) (map[string]engine.Feeder, error) {
	m, err := scenario.LoadFeeders(t, t.BaseDir, 0)
	if err != nil {
		return nil, err
	}
	out := make(map[string]engine.Feeder, len(m))
	for k, f := range m {
		out[k] = f
	}
	return out, nil
}
