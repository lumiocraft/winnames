package templates

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

var want = []string{"breakpoint", "checkout", "login", "rest-crud", "soak", "spike", "stress", "websocket-chat"}

func load(t *testing.T, name string) spec.Test {
	t.Helper()
	b, err := Get(name)
	if err != nil {
		t.Fatal(err)
	}
	var tt spec.Test
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true) // a misspelt field is a failure, not silence
	if err := dec.Decode(&tt); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return tt
}

func TestAllTemplatesPresent(t *testing.T) {
	got := strings.Join(Names(), ",")
	if got != strings.Join(want, ",") {
		t.Fatalf("templates = %s", got)
	}
	for _, i := range List() {
		if i.Description == "" {
			t.Errorf("%s has no description line", i.Name)
		}
	}
	if _, err := Get("nope"); err == nil {
		t.Fatal("unknown template should error")
	}
}

var (
	checkKinds = map[string]bool{"status": true, "status_in": true, "body_contains": true, "body_not_contains": true, "json_eq": true, "latency_lt": true, "header_eq": true}
	aggs       = map[string]bool{"p50": true, "p90": true, "p95": true, "p99": true, "p999": true, "avg": true, "min": true, "max": true, "rate": true, "count": true}
	ops        = map[string]bool{"<": true, "<=": true, ">": true, ">=": true}
	varRe      = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.]+)\s*\}\}`)
	builtins   = map[string]bool{"uuid": true, "vu": true}
)

func TestTemplatesAreSafeAndConsistent(t *testing.T) {
	for _, name := range want {
		tt := load(t, name)
		if tt.Name != name {
			t.Errorf("%s: name field is %q", name, tt.Name)
		}
		// Local mock only, and accepted by the safety gate with no flags.
		if tt.Target.BaseURL != "http://localhost:8787" {
			t.Errorf("%s: target %s, must be the local mock", name, tt.Target.BaseURL)
		}
		if d := safety.Check(&tt, safety.Options{}); d.Err() != nil {
			t.Errorf("%s: safety refused: %v", name, d.Err())
		}
		raw, _ := Get(name)
		if strings.Contains(strings.ToLower(string(raw)), "duoforge") {
			t.Errorf("%s mentions a blocked host", name)
		}
		feeders := map[string]bool{}
		for _, f := range tt.Feeders {
			feeders[f.Name] = true
		}
		files, _ := Files(name)
		for _, f := range tt.Feeders {
			if _, ok := files[f.File]; !ok {
				t.Errorf("%s: feeder file %s is not shipped", name, f.File)
			}
		}
		for _, sc := range tt.Scenarios {
			w := sc.Workload
			if w.Model != "open" && w.Model != "closed" {
				t.Errorf("%s/%s: model %q", name, sc.Name, w.Model)
			}
			if w.Duration == 0 && len(w.Stages) == 0 && w.Profile == "" {
				t.Errorf("%s/%s: no duration, stages or profile", name, sc.Name)
			}
			if w.Model == "open" && w.VUPool == 0 {
				t.Errorf("%s/%s: open model needs vu_pool", name, sc.Name)
			}
			if w.VUPool > safety.DefaultMaxVUs {
				t.Errorf("%s/%s: vu_pool %d above the default cap", name, sc.Name, w.VUPool)
			}
			peak := w.Rate
			for _, s := range w.Stages {
				if s.Target > peak {
					peak = s.Target
				}
			}
			if w.Model == "open" && peak > safety.DefaultMaxRate {
				t.Errorf("%s/%s: peak rate %.0f above the default cap", name, sc.Name, peak)
			}
			defined := map[string]bool{}
			seen := map[string]bool{}
			for _, st := range sc.Steps {
				if seen[st.Name] {
					t.Errorf("%s/%s: duplicate step %s", name, sc.Name, st.Name)
				}
				seen[st.Name] = true
				text := ""
				if st.HTTP != nil {
					text += st.HTTP.Path + st.HTTP.Body
					for _, v := range st.HTTP.Headers {
						text += v
					}
				}
				if st.WS != nil {
					text += st.WS.Message
				}
				for _, m := range varRe.FindAllStringSubmatch(text, -1) {
					v := m[1]
					root := strings.SplitN(v, ".", 2)[0]
					if !(builtins[v] || defined[v] || tt.Vars[v] != "" || feeders[root]) {
						t.Errorf("%s/%s/%s: {{%s}} is used before it is defined", name, sc.Name, st.Name, v)
					}
				}
				for _, e := range st.Extract {
					defined[e.Var] = true
				}
				for _, c := range st.Checks {
					if !checkKinds[c.Kind] {
						t.Errorf("%s/%s/%s: unknown check %q", name, sc.Name, st.Name, c.Kind)
					}
				}
				if st.Protocol == "ws" && st.WS == nil || st.Protocol != "ws" && st.HTTP == nil {
					t.Errorf("%s/%s/%s: protocol and body do not match", name, sc.Name, st.Name)
				}
			}
		}
		if len(tt.Thresholds) == 0 {
			t.Errorf("%s: no thresholds, so it can never fail", name)
		}
		for _, th := range tt.Thresholds {
			if !aggs[th.Agg] || !ops[th.Op] {
				t.Errorf("%s: bad threshold %+v", name, th)
			}
		}
	}
}

func TestBreakpointAborts(t *testing.T) {
	tt := load(t, "breakpoint")
	if tt.Scenarios[0].Workload.Profile != "breakpoint" {
		t.Fatal("breakpoint template must use the breakpoint profile")
	}
	n := 0
	for _, th := range tt.Thresholds {
		if th.AbortOn {
			n++
		}
	}
	if n == 0 {
		t.Fatal("breakpoint needs a threshold with abort_on_fail")
	}
}

func TestFilesShipData(t *testing.T) {
	f, err := Files("login")
	if err != nil || len(f["data/users.csv"]) == 0 || len(f["login.yaml"]) == 0 {
		t.Fatalf("login files: %v %v", err, f)
	}
	if f2, _ := Files("spike"); len(f2) != 1 {
		t.Fatalf("spike should be one file, got %d", len(f2))
	}
}
