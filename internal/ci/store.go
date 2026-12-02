package ci

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Store keeps finished runs as JSON files in a directory (one file per run,
// plus a `baseline` pointer file). Nothing is ever deleted by classload.
type Store struct{ Dir string }

// Entry is one row of the run list.
type Entry struct {
	mod      time.Time // file save time, used only for ordering
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Saved    string    `json:"saved"`
	Duration float64   `json:"duration_s"`
	Baseline bool      `json:"baseline,omitempty"`
}

var idSafe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
var validID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(-[0-9]+)?_[a-zA-Z0-9_-]*$`)

// Save writes the summary and returns its id (UTC time plus test name).
func (st Store) Save(s *Summary, now time.Time) (string, error) {
	if len(s.Metrics) == 0 {
		return "", errors.New("refusing to store a run with no metrics")
	}
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		return "", err
	}
	name := strings.Trim(idSafe.ReplaceAllString(s.Name, "-"), "-")
	base := now.UTC().Format("20060102-150405")
	id := base + "_" + name
	for n := 2; ; n++ { // never overwrite an existing run
		if _, err := os.Stat(st.path(id)); errors.Is(err, os.ErrNotExist) {
			break
		}
		id = fmt.Sprintf("%s-%d_%s", base, n, name)
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return id, os.WriteFile(st.path(id), b, 0o644)
}

func (st Store) path(id string) string { return filepath.Join(st.Dir, id+".json") }

func (st Store) baselineID() string {
	b, err := os.ReadFile(filepath.Join(st.Dir, "baseline"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Pin marks a run as the baseline.
func (st Store) Pin(id string) error {
	id, err := st.Resolve(id)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(st.Dir, "baseline"), []byte(id+"\n"), 0o644)
}

// List returns runs newest first. A name filter matches as a substring.
func (st Store) List(filter string) ([]Entry, error) {
	files, err := os.ReadDir(st.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	bl := st.baselineID()
	var out []Entry
	for _, f := range files {
		id := strings.TrimSuffix(f.Name(), ".json")
		if f.IsDir() || id == f.Name() || !validID.MatchString(id) {
			continue
		}
		s, err := LoadSummary(st.path(id))
		if err != nil || !strings.Contains(s.Name, filter) {
			continue
		}
		t, _ := time.Parse("20060102-150405", strings.SplitN(strings.SplitN(id, "_", 2)[0], "-", 3)[0]+"-"+strings.SplitN(strings.SplitN(id, "_", 2)[0], "-", 3)[1])
		var mod time.Time
		if fi, e := os.Stat(st.path(id)); e == nil {
			mod = fi.ModTime()
		}
		out = append(out, Entry{mod: mod, ID: id, Name: s.Name, Saved: t.Format(time.RFC3339), Duration: s.Duration, Baseline: id == bl})
	}
	// newest first by save time (nanoseconds), so two saves in one second order correctly
	sort.Slice(out, func(i, j int) bool {
		if !out[i].mod.Equal(out[j].mod) {
			return out[i].mod.After(out[j].mod)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// Resolve turns "latest", "baseline", an id or a unique id prefix into an id.
func (st Store) Resolve(ref string) (string, error) {
	switch ref {
	case "baseline":
		id := st.baselineID()
		if id == "" {
			return "", errors.New("no baseline pinned yet (use: runs pin <id>)")
		}
		ref = id
	case "latest", "":
		l, err := st.List("")
		if err != nil || len(l) == 0 {
			return "", errors.New("no runs stored yet")
		}
		return l[0].ID, nil
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]+$`).MatchString(ref) {
		return "", fmt.Errorf("bad run id %q", ref)
	}
	l, _ := st.List("")
	var hit []string
	for _, e := range l {
		if e.ID == ref {
			return ref, nil
		}
		if strings.HasPrefix(e.ID, ref) {
			hit = append(hit, e.ID)
		}
	}
	switch len(hit) {
	case 0:
		return "", fmt.Errorf("no run matches %q", ref)
	case 1:
		return hit[0], nil
	}
	return "", fmt.Errorf("%q is ambiguous (%d runs match)", ref, len(hit))
}

// Load reads a run by reference (see Resolve).
func (st Store) Load(ref string) (*Summary, string, error) {
	id, err := st.Resolve(ref)
	if err != nil {
		return nil, "", err
	}
	s, err := LoadSummary(st.path(id))
	return s, id, err
}

// StatDiff is one statistic of one metric in two runs.
type StatDiff struct {
	A      float64  `json:"a"`
	B      float64  `json:"b"`
	Delta  float64  `json:"delta"`
	Pct    *float64 `json:"pct"`    // nil when A is 0 (no meaningful percentage)
	Better string   `json:"better"` // "b", "a" or "same"
}

// MetricDiff is the comparison of one metric. OnlyIn is "a" or "b" if the
// metric exists in only one run.
type MetricDiff struct {
	Name   string              `json:"name"`
	OnlyIn string              `json:"only_in,omitempty"`
	Stats  map[string]StatDiff `json:"stats,omitempty"`
}

// Diff is plain data for reports: run A against run B.
type Diff struct {
	A       string       `json:"a"`
	B       string       `json:"b"`
	Metrics []MetricDiff `json:"metrics"`
}

var statNames = []string{"count", "rate", "min", "avg", "med", "p(90)", "p(95)", "p(99)", "p(99.9)", "max"}

// CompareRuns diffs two summaries. Lower is better for latency stats and for
// failure-ratio metrics (name contains "fail" or "error"); higher is better
// for throughput (`rate` of other metrics, `count` is neutral).
func CompareRuns(a, b *Summary) Diff {
	d := Diff{}
	seen := map[string]bool{}
	var names []string
	for n := range a.Metrics {
		names = append(names, n)
		seen[n] = true
	}
	for n := range b.Metrics {
		if !seen[n] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		ma, oa := a.Metrics[n]
		mb, ob := b.Metrics[n]
		md := MetricDiff{Name: n}
		switch {
		case !oa:
			md.OnlyIn = "b"
		case !ob:
			md.OnlyIn = "a"
		default:
			md.Stats = map[string]StatDiff{}
			failish := strings.Contains(n, "fail") || strings.Contains(n, "error")
			for _, sn := range statNames {
				va, _ := ma.stat(sn)
				vb, _ := mb.stat(sn)
				if va == 0 && vb == 0 {
					continue
				}
				sd := StatDiff{A: va, B: vb, Delta: vb - va, Better: "same"}
				if va != 0 {
					p := (vb - va) / va * 100
					sd.Pct = &p
				}
				if sn != "count" && vb != va {
					higherBetter := sn == "rate" && !failish
					if (vb > va) == higherBetter {
						sd.Better = "b"
					} else {
						sd.Better = "a"
					}
				}
				md.Stats[sn] = sd
			}
		}
		d.Metrics = append(d.Metrics, md)
	}
	return d
}
