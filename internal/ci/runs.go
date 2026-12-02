package ci

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultStoreDir is $CLASSLOAD_HOME/runs, else ~/.classload/runs.
func DefaultStoreDir() string {
	if h := os.Getenv("CLASSLOAD_HOME"); h != "" {
		return filepath.Join(h, "runs")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".classload", "runs")
}

// Runs implements `classload runs <save|list|show|pin|compare>`.
func Runs(args []string, stdout, stderr io.Writer) int {
	usage := func(msg string) int {
		fmt.Fprintln(stderr, "classload runs:", msg)
		fmt.Fprintln(stderr, "usage: runs [--dir D] save FILE [--name N] | list [NAME] | show REF | pin REF | compare A B   (A and B are run REFs, not files; REF: id, prefix, latest, baseline)")
		return ExitUsage
	}
	dir := DefaultStoreDir()
	if len(args) >= 2 && args[0] == "--dir" {
		dir, args = args[1], args[2:]
	}
	if len(args) == 0 {
		return usage("missing command")
	}
	st := Store{Dir: dir}
	fail := func(err error) int { fmt.Fprintln(stderr, "classload runs:", err); return ExitUsage }
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	switch args[0] {
	case "save":
		var file, name string
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "--name" && i+1 < len(rest):
				name = rest[i+1]
				i++
			case strings.HasPrefix(rest[i], "--name="):
				name = strings.TrimPrefix(rest[i], "--name=")
			case file == "" && !strings.HasPrefix(rest[i], "-"):
				file = rest[i]
			default:
				return usage("save takes one summary file and an optional --name")
			}
		}
		if file == "" {
			return usage("save needs one summary file")
		}
		s, err := LoadSummary(file)
		if err == nil && name != "" {
			s.Name = name
		}
		if err != nil {
			return fail(err)
		}
		id, err := st.Save(s, time.Now())
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, id)
	case "list":
		f := ""
		if len(args) > 1 {
			f = args[1]
		}
		l, err := st.List(f)
		if err != nil {
			return fail(err)
		}
		if len(l) == 0 {
			fmt.Fprintln(stdout, "no runs stored")
		}
		for _, e := range l {
			mark := " "
			if e.Baseline {
				mark = "*"
			}
			fmt.Fprintf(stdout, "%s %-40s %6.0fs  %s\n", mark, e.ID, e.Duration, e.Name)
		}
	case "show":
		if len(args) != 2 {
			return usage("show needs a run reference")
		}
		s, id, err := st.Load(args[1])
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, id)
		enc.Encode(s)
	case "pin":
		if len(args) != 2 {
			return usage("pin needs a run reference")
		}
		if err := st.Pin(args[1]); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "baseline pinned")
	case "compare":
		if len(args) != 3 {
			return usage("compare needs two run references")
		}
		a, ida, err := st.Load(args[1])
		if err != nil {
			return fail(err)
		}
		b, idb, err := st.Load(args[2])
		if err != nil {
			return fail(err)
		}
		d := CompareRuns(a, b)
		d.A, d.B = ida, idb
		enc.Encode(d)
	default:
		return usage("unknown command " + args[0])
	}
	return ExitPass
}
