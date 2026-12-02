package scenario

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lumiocraft/classload/internal/spec"
)

// Limits that stop a wrong file from eating the generator's memory.
const (
	MaxFeederBytes = 64 << 20
	MaxFeederRows  = 2_000_000
)

// DataFeeder serves rows of a CSV or JSON file to iterations. It satisfies
// engine.Feeder. Row keys are the bare field names (CSV header, JSON keys);
// the engine exposes them to templates as {{feederName.field}}.
//
// Strategies:
//
//	queue     every row is handed out once across all VUs, then Next reports ok=false
//	circular  rows in order across all VUs, wrapping around (the default)
//	random    a uniformly random row each time
type DataFeeder struct {
	Name     string
	Fields   []string
	rows     []map[string]string
	strategy string
	next     atomic.Int64
	mu       sync.Mutex
	rng      *rand.Rand
}

// Len is the number of rows.
func (f *DataFeeder) Len() int { return len(f.rows) }

// Next implements engine.Feeder. The returned map is a copy, safe to keep.
func (f *DataFeeder) Next(vu int) (map[string]string, bool) {
	n := len(f.rows)
	if n == 0 {
		return nil, false
	}
	var i int
	switch f.strategy {
	case "queue":
		k := f.next.Add(1) - 1
		if k >= int64(n) {
			return nil, false
		}
		i = int(k)
	case "random":
		f.mu.Lock()
		i = f.rng.Intn(n)
		f.mu.Unlock()
	default:
		i = int((f.next.Add(1) - 1) % int64(n))
	}
	out := make(map[string]string, len(f.rows[i]))
	for k, v := range f.rows[i] {
		out[k] = v
	}
	return out, true
}

// LoadFeeders reads every feeder of the test. Files are resolved relative to
// baseDir and may not lead outside it: a test file that arrives from elsewhere
// (a worker receiving a plan, an imported collection) must not read arbitrary
// files from this machine. seed makes "random" repeatable (0 means 1).
func LoadFeeders(t *spec.Test, baseDir string, seed int64) (map[string]*DataFeeder, error) {
	if seed == 0 {
		seed = 1
	}
	out := map[string]*DataFeeder{}
	var errs []string
	for i, fs := range t.Feeders {
		f, err := loadFeeder(fs, baseDir, seed+int64(i))
		if err != nil {
			errs = append(errs, fmt.Sprintf("feeder %q: %v", fs.Name, err))
			continue
		}
		out[fs.Name] = f
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return out, nil
}

func loadFeeder(fs spec.Feeder, baseDir string, seed int64) (*DataFeeder, error) {
	path, err := safeJoin(baseDir, fs.File)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %v", fs.File, errText(err))
	}
	if st.Size() > MaxFeederBytes {
		return nil, fmt.Errorf("%s is larger than %d MB", fs.File, MaxFeederBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	f := &DataFeeder{Name: fs.Name, strategy: fs.Strategy, rng: rand.New(rand.NewSource(seed))}
	if f.strategy == "" {
		f.strategy = "circular"
	}
	if f.strategy != "circular" && f.strategy != "queue" && f.strategy != "random" {
		return nil, fmt.Errorf("unknown strategy %q (use queue, circular or random)", f.strategy)
	}
	format := fs.Format
	if format == "" {
		format = "csv"
		if strings.EqualFold(filepath.Ext(fs.File), ".json") {
			format = "json"
		}
	}
	switch format {
	case "csv":
		err = f.readCSV(data)
	case "json":
		err = f.readJSON(data)
	default:
		err = fmt.Errorf("format %q is not csv or json", format)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v", fs.File, err)
	}
	if len(f.rows) == 0 {
		return nil, fmt.Errorf("%s has no data rows", fs.File)
	}
	return f, nil
}

func errText(err error) string {
	if os.IsNotExist(err) {
		return "file not found"
	}
	return err.Error()
}

func safeJoin(base, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("file is not set")
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("file %q must be a relative path (next to the test file)", rel)
	}
	if base == "" {
		base = "."
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	p := filepath.Join(absBase, rel)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
		if rb, err := filepath.EvalSymlinks(absBase); err == nil {
			absBase = rb
		}
	}
	if p != absBase && !strings.HasPrefix(p, absBase+string(filepath.Separator)) {
		return "", fmt.Errorf("file %q leads outside the test file's folder", rel)
	}
	return p, nil
}

func (f *DataFeeder) readCSV(data []byte) error {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = 0 // every row must match the header
	r.TrimLeadingSpace = true
	head, err := r.Read()
	if err == io.EOF {
		return fmt.Errorf("the file is empty, the first line must be the column names")
	}
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range head {
		head[i] = strings.TrimSpace(head[i])
		if !validName(head[i]) {
			return fmt.Errorf("column %d name %q must be letters, digits and _ and not start with a digit", i+1, head[i])
		}
		if seen[head[i]] {
			return fmt.Errorf("column name %q appears twice", head[i])
		}
		seen[head[i]] = true
	}
	f.Fields = head
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if len(f.rows) >= MaxFeederRows {
			return fmt.Errorf("more than %d rows", MaxFeederRows)
		}
		row := make(map[string]string, len(head))
		for i, h := range head {
			row[h] = rec[i]
		}
		f.rows = append(f.rows, row)
	}
	return nil
}

func (f *DataFeeder) readJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var arr []map[string]any
	if err := dec.Decode(&arr); err != nil {
		return fmt.Errorf("expected a JSON array of objects (%v)", err)
	}
	set := map[string]bool{}
	for n, o := range arr {
		if len(f.rows) >= MaxFeederRows {
			return fmt.Errorf("more than %d rows", MaxFeederRows)
		}
		row := make(map[string]string, len(o))
		for k, v := range o {
			if !validName(k) {
				return fmt.Errorf("item %d: key %q must be letters, digits and _ and not start with a digit", n+1, k)
			}
			row[k] = jsonString(v)
			set[k] = true
		}
		f.rows = append(f.rows, row)
	}
	for k := range set {
		f.Fields = append(f.Fields, k)
	}
	sort.Strings(f.Fields)
	for n, row := range f.rows {
		for _, k := range f.Fields {
			if _, ok := row[k]; !ok {
				return fmt.Errorf("item %d has no %q, every item needs the same keys", n+1, k)
			}
		}
	}
	return nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		switch {
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
