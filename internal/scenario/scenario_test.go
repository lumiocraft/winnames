package scenario

import (
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

const good = `
name: shop
vars: {user: demo}
target: {base_url: "http://localhost:8787", request_timeout: 5}
feeders:
  - {name: users, file: users.csv}
scenarios:
  - name: browse
    workload: {model: closed, vus: 5, duration: 10}
    think: {kind: uniform, min: 100ms, max: 0.4}
    steps:
      - name: login
        http: {method: post, path: /login, body: '{"u":"{{users.email}}","id":"{{uuid}}","n":{{vu}}}'}
        extract: [{var: token, from: body_json, expr: data.token}]
        checks: [{kind: status, value: "200"}]
      - name: me
        http: {path: /me, headers: {Authorization: "Bearer {{token}}"}}
thresholds:
  - {metric: http_req_duration, agg: p95, op: "<", value: 300}
`

func load(t *testing.T, s string) *spec.Test {
	t.Helper()
	tt, err := Load("t.yaml", strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return tt
}

func TestLoadGoodFileAndDefaults(t *testing.T) {
	tt := load(t, good)
	if errs := Validate(tt); len(errs) != 0 {
		t.Fatalf("unexpected problems: %v", errs)
	}
	w := tt.Scenarios[0].Workload
	if w.Duration.D() != 10*time.Second || tt.Target.RequestTimeout.D() != 5*time.Second {
		t.Fatalf("numbers are seconds: %v %v", w.Duration, tt.Target.RequestTimeout)
	}
	if tt.Scenarios[0].Think.Max.D() != 400*time.Millisecond {
		t.Fatalf("0.4 s: %v", tt.Scenarios[0].Think.Max)
	}
	st := tt.Scenarios[0].Steps[0]
	if st.HTTP.Method != "POST" || st.Protocol != "http" {
		t.Fatalf("defaults: %+v", st)
	}
	if tt.Feeders[0].Format != "csv" || tt.Feeders[0].Strategy != "circular" {
		t.Fatalf("feeder defaults: %+v", tt.Feeders[0])
	}
}

func TestStrictDecodingNamesTheLine(t *testing.T) {
	_, err := Load("t.yaml", strings.NewReader("name: x\ntarget:\n  base_url: http://localhost\n  keepalive: true\nscenarios: []\n"))
	if err == nil || !strings.Contains(err.Error(), "line 4") || !strings.Contains(err.Error(), "keepalive") {
		t.Fatalf("want a line 4 error naming keepalive, got %v", err)
	}
	if _, err := Load("t.txt", strings.NewReader("a: b")); err == nil {
		t.Fatal("wrong extension should fail")
	}
	if _, err := Load("t.yaml", strings.NewReader("")); err == nil {
		t.Fatal("empty file should fail")
	}
	if _, err := Load("t.yaml", strings.NewReader("name: [unclosed")); err == nil {
		t.Fatal("bad yaml should fail")
	}
}

func TestEnvSubstitution(t *testing.T) {
	t.Setenv("CL_HOST", "localhost:9")
	tt := loadRaw(t, "name: e\ntarget: {base_url: 'http://${CL_HOST}'}\nvars: {a: '${CL_NOPE:-fallback}'}\nscenarios: []\n")
	if tt.Target.BaseURL != "http://localhost:9" || tt.Vars["a"] != "fallback" {
		t.Fatalf("%+v", tt)
	}
	_, err := Load("t.yaml", strings.NewReader("name: e\ntarget: {base_url: 'http://${CL_MISSING_ONE}'}\nscenarios: []\n"))
	if err == nil || !strings.Contains(err.Error(), "CL_MISSING_ONE") || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("missing env var must be named: %v", err)
	}
}

func TestPresetsCompileToStages(t *testing.T) {
	for _, tc := range []struct {
		profile string
		stages  int
		peak    float64
		total   bool
	}{{"soak", 3, 50, true}, {"spike", 5, 50, true}, {"stress", 6, 50, true}, {"breakpoint", 1, 100, true}} {
		tt := load(t, "name: p\ntarget: {base_url: 'http://localhost:1'}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 50, duration: 10m, profile: "+tc.profile+"}\n    steps: [{name: a, http: {path: /}}]\nthresholds: [{metric: http_req_failed, agg: rate, op: '<', value: 0.5, abort_on_fail: true}]\n")
		w := tt.Scenarios[0].Workload
		if len(w.Stages) != tc.stages {
			t.Errorf("%s: %d stages", tc.profile, len(w.Stages))
		}
		if got := PeakTarget(w); got != tc.peak {
			t.Errorf("%s: peak %v want %v", tc.profile, got, tc.peak)
		}
		if d := StagesTotal(w.Stages) - 10*time.Minute; d < -time.Millisecond || d > time.Millisecond {
			t.Errorf("%s: stages total %v, want 10m", tc.profile, StagesTotal(w.Stages))
		}
		if w.Profile != "" || w.VUs != 0 || w.Duration != 0 {
			t.Errorf("%s: shorthand fields must be cleared after expansion: %+v", tc.profile, w)
		}
		before := len(w.Stages)
		if err := ExpandPresets(tt); err != nil || len(tt.Scenarios[0].Workload.Stages) != before {
			t.Errorf("%s: expansion must be repeatable", tc.profile)
		}
	}
	// open model: the peak is the rate
	tt := load(t, "name: p\ntarget: {base_url: 'http://localhost:1'}\nscenarios:\n  - name: s\n    workload: {model: open, rate: 20, duration: 1m, profile: soak}\n    steps: [{name: a, http: {path: /}}]\n")
	if PeakTarget(tt.Scenarios[0].Workload) != 20 {
		t.Fatal("open soak peak should be the rate")
	}
}

func TestPresetErrors(t *testing.T) {
	for name, tc := range map[string]struct{ wl, frag, extra string }{
		"both":        {"model: closed, vus: 5, duration: 1m, profile: soak, stages: [{duration: 1s, target: 1}]", "either profile or stages", ""},
		"no peak":     {"model: closed, duration: 1m, profile: soak", "needs a peak", ""},
		"no duration": {"model: closed, vus: 3, profile: soak", "needs a peak", ""},
		"unknown":     {"model: closed, vus: 3, duration: 1m, profile: wobble", "unknown profile", ""},
		"breakpoint":  {"model: open, rate: 10, duration: 1m, profile: breakpoint", "abort_on_fail", ""},
	} {
		_, err := Load("t.yaml", strings.NewReader("name: p\ntarget: {base_url: 'http://localhost:1'}\nscenarios:\n  - name: s\n    workload: {"+tc.wl+"}\n    steps: [{name: a, http: {path: /}}]\n"))
		if err == nil || !strings.Contains(err.Error(), tc.frag) {
			t.Errorf("%s: want %q got %v", name, tc.frag, err)
		}
	}
}

func TestValidateReportsEverything(t *testing.T) {
	tt := loadRaw(t, `
name: bad
target: {base_url: "ftp://x"}
vars: {uuid: a, "1x": b}
feeders: [{name: f, file: x.csv, strategy: weird}]
scenarios:
  - name: a
    workload: {model: open, rate: 0, vu_pool: 2, prealloc_vus: 5}
    think: {kind: uniform, min: 2s, max: 1s}
    steps:
      - {name: s1, http: {method: FETCH, path: nope}, extract: [{var: v, from: body_regex, expr: "(a)(b)"}], checks: [{kind: status, value: abc}, {kind: nothing}]}
      - {name: s1, http: {path: "/{{ghost}}/{{f.id}}/{{zzz.id}}"}}
      - {name: s2, http: {path: "/{{random_int 1}}"}}
      - {name: s3, protocol: ws}
  - name: a
    workload: {model: closed, vus: 1, duration: 1s, rate: 3, vu_pool: 4}
    steps: []
thresholds:
  - {metric: bogus, agg: p95, op: "<", value: 1}
  - {metric: http_req_failed, agg: p95, op: "=", value: 1}
  - {metric: iterations, agg: count, op: ">", value: 1, scenario: nope}
`)
	errs := Validate(tt)
	text := ""
	for _, e := range errs {
		text += e.Error() + "\n"
	}
	for _, want := range []string{
		"target.base_url", "built-in name", `name "1x"`, "strategy", "rate must be greater than 0", "duration must be greater than 0",
		"kind uniform", "method \"FETCH\"", "must start with /", "exactly one (group)", "must be a status code", `kind "nothing"`,
		"step name is used twice", "{{ghost}} is not defined", "no feeder with that name", "takes 2 argument", "ws: block", "name is used twice",
		"belong to the open model", "prealloc_vus must be between", "add at least one step", "metric \"bogus\"", "cannot be measured", `op "="`, `scenario "nope" does not exist`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing problem containing %q", want)
		}
	}
	if t.Failed() {
		t.Log(text)
	}
}

func TestRenderBuiltinsAndVars(t *testing.T) {
	env := Env{Rand: rand.New(rand.NewSource(1)), VU: 7, Iter: 3, Now: func() time.Time { return time.Unix(1700000000, 0) },
		Lookup: func(n string) (string, bool) {
			v := map[string]string{"a": "A", "users.email": "x@y.z"}
			s, ok := v[n]
			return s, ok
		}}
	got, err := Render("{{a}}-{{ users.email }}-{{vu}}-{{iter}}-{{timestamp}}-{{pick red green}}", env)
	if err != nil || !strings.HasPrefix(got, "A-x@y.z-7-3-1700000000-") {
		t.Fatalf("%q %v", got, err)
	}
	u, _ := Render("{{uuid}}", env)
	if len(u) != 36 || u[14] != '4' {
		t.Fatalf("uuid v4 shape: %s", u)
	}
	n, _ := Render("{{random_int 5 5}}{{random_hex 6}}", env)
	if !strings.HasPrefix(n, "5") || len(n) != 7 {
		t.Fatalf("%s", n)
	}
	if _, err := Render("{{missing}}", env); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("unknown variable must error: %v", err)
	}
	if _, err := Render("{{random_int a b}}", env); err == nil {
		t.Fatal("bad args must error")
	}
	if _, err := Render("{{open", env); err == nil {
		t.Fatal("unclosed must error")
	}
	if s, _ := Render("no braces", env); s != "no braces" {
		t.Fatal("literal text must pass through")
	}
	// same seed, same output
	a1, _ := Render("{{uuid}}{{random_string 8}}", Env{Rand: rand.New(rand.NewSource(9))})
	a2, _ := Render("{{uuid}}{{random_string 8}}", Env{Rand: rand.New(rand.NewSource(9))})
	if a1 != a2 {
		t.Fatal("seeded rendering must repeat")
	}
	em, _ := Render("{{random_email}}", env)
	if !strings.HasSuffix(em, "@example.test") {
		t.Fatal("random_email must use the reserved example.test domain")
	}
}

func resp(body string) proto.Response {
	h := http.Header{}
	h.Set("X-Id", "abc")
	h.Add("Set-Cookie", "sid=s123; Path=/")
	h.Set("Content-Type", "application/json")
	n := time.Unix(100, 0)
	return proto.Response{Status: 201, Header: h, Body: []byte(body), Start: n, End: n.Add(120 * time.Millisecond)}
}

func TestExtract(t *testing.T) {
	r := resp(`{"data":{"token":"tok","n":12345678901234,"f":1.5,"items":[{"id":7},{"id":8}],"ok":true,"nil":null}}`)
	for _, tc := range []struct{ from, expr, want string }{
		{"body_json", "data.token", "tok"}, {"body_json", "$.data.items[1].id", "8"}, {"body_json", "data.items.0.id", "7"},
		{"body_json", "data.n", "12345678901234"}, {"body_json", "data.f", "1.5"}, {"body_json", "data.ok", "true"}, {"body_json", "data.nil", "null"},
		{"body_json", "data.items", `[{"id":7},{"id":8}]`}, {"header", "x-id", "abc"}, {"cookie", "sid", "s123"},
		{"status", "", "201"}, {"body_regex", `"token":"(\w+)"`, "tok"}, {"body_regex", `data`, "data"},
	} {
		got, err := Extract(spec.Extract{Var: "v", From: tc.from, Expr: tc.expr}, r)
		if err != nil || got != tc.want {
			t.Errorf("%s %s: got %q err %v want %q", tc.from, tc.expr, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ from, expr, frag string }{
		{"body_json", "data.nope", "not found"}, {"body_json", "data.items.9", "array has 2"}, {"body_json", "data.token.x", "not an object"},
		{"header", "X-Nope", "not in the response"}, {"cookie", "zz", "not set"}, {"body_regex", "zzz(", "bad regex"}, {"body_regex", "(zzz)", "matched nothing"}, {"ftp", "", "unknown extract source"},
	} {
		_, err := Extract(spec.Extract{Var: "v", From: tc.from, Expr: tc.expr}, r)
		if err == nil || !strings.Contains(err.Error(), tc.frag) {
			t.Errorf("%s %s: want error with %q, got %v", tc.from, tc.expr, tc.frag, err)
		}
	}
	if _, err := Extract(spec.Extract{From: "body_json", Expr: "a"}, resp("<html>")); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Errorf("non-JSON body: %v", err)
	}
	if _, err := Extract(spec.Extract{From: "body_json", Expr: "a"}, resp("")); err == nil {
		t.Error("empty body")
	}
}

func TestChecks(t *testing.T) {
	r := resp(`{"a":{"b":"x"},"n":5}`)
	pass := []spec.Check{{Kind: "status", Value: "201"}, {Kind: "status_in", Value: "200, 201"}, {Kind: "status_in", Value: "2xx"},
		{Kind: "body_contains", Value: "\"b\""}, {Kind: "body_not_contains", Value: "error"}, {Kind: "body_regex", Value: `"n":\d`},
		{Kind: "json_eq", Expr: "a.b", Value: "x"}, {Kind: "json_eq", Expr: "n", Value: "5"}, {Kind: "json_exists", Expr: "a"},
		{Kind: "latency_lt", Value: "200ms"}, {Kind: "header_eq", Expr: "x-id", Value: "abc"}, {Kind: "header_contains", Expr: "content-type", Value: "json"}}
	for _, c := range pass {
		if ok, why := Eval(c, r); !ok {
			t.Errorf("%+v should pass: %s", c, why)
		}
	}
	fail := []spec.Check{{Kind: "status", Value: "200"}, {Kind: "status", Value: "x"}, {Kind: "status_in", Value: "4xx,500"}, {Kind: "body_contains", Value: "zzz"},
		{Kind: "body_not_contains", Value: "\"b\""}, {Kind: "body_regex", Value: "zzz"}, {Kind: "json_eq", Expr: "a.b", Value: "y"}, {Kind: "json_exists", Expr: "q"},
		{Kind: "latency_lt", Value: "100ms"}, {Kind: "latency_lt", Value: "soon"}, {Kind: "header_eq", Expr: "x-id", Value: "no"}, {Kind: "wat"}}
	for _, c := range fail {
		ok, why := Eval(c, r)
		if ok || why == "" {
			t.Errorf("%+v should fail with a reason", c)
		}
	}
	if ok, why := Eval(spec.Check{Kind: "status", Value: "200"}, proto.Response{Err: "timeout"}); ok || !strings.Contains(why, "timeout") {
		t.Errorf("transport error must fail the check with the reason: %v %q", ok, why)
	}
}

func TestThinkDuration(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	ms := time.Millisecond
	if ThinkDuration(spec.Think{}, r) != 0 || ThinkDuration(spec.Think{Kind: "none"}, r) != 0 {
		t.Fatal("none")
	}
	if ThinkDuration(spec.Think{Kind: "fixed", Mean: spec.Duration(50 * ms)}, r) != 50*ms || ThinkDuration(spec.Think{Kind: "fixed", Min: spec.Duration(7 * ms)}, r) != 7*ms {
		t.Fatal("fixed")
	}
	var sum float64
	for i := 0; i < 20000; i++ {
		d := ThinkDuration(spec.Think{Kind: "uniform", Min: spec.Duration(100 * ms), Max: spec.Duration(300 * ms)}, r)
		if d < 100*ms || d > 300*ms {
			t.Fatalf("uniform out of range: %v", d)
		}
		sum += float64(d)
	}
	if m := sum / 20000 / float64(ms); math.Abs(m-200) > 5 {
		t.Fatalf("uniform mean %.1f ms", m)
	}
	sum = 0
	for i := 0; i < 50000; i++ {
		d := ThinkDuration(spec.Think{Kind: "exponential", Mean: spec.Duration(100 * ms)}, r)
		if d < 0 {
			t.Fatal("negative")
		}
		sum += float64(d)
	}
	if m := sum / 50000 / float64(ms); math.Abs(m-100) > 5 {
		t.Fatalf("exponential mean %.1f ms", m)
	}
	for i := 0; i < 5000; i++ {
		d := ThinkDuration(spec.Think{Kind: "normal", Mean: spec.Duration(50 * ms), Stddev: spec.Duration(100 * ms), Min: spec.Duration(10 * ms), Max: spec.Duration(200 * ms)}, r)
		if d < 10*ms || d > 200*ms {
			t.Fatalf("normal not clamped: %v", d)
		}
	}
}

// loadRaw parses without validating, to test Validate on broken files.
func loadRaw(t *testing.T, s string) *spec.Test {
	t.Helper()
	var tt spec.Test
	if err := decodeYAML([]byte(s), &tt); err != nil {
		t.Fatal(err)
	}
	ApplyDefaults(&tt)
	return &tt
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFeederStrategies(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"u.csv":  "\xef\xbb\xbfemail,name\na@x.io,A\nb@x.io,\"B, Jr\"\nc@x.io,C\n",
		"u.json": `[{"id":1,"tag":"x"},{"id":2,"tag":"y"}]`,
	})
	tt := &spec.Test{Feeders: []spec.Feeder{{Name: "q", File: "u.csv", Strategy: "queue"}, {Name: "c", File: "u.csv", Strategy: "circular"}, {Name: "r", File: "u.csv", Strategy: "random"}, {Name: "j", File: "u.json", Strategy: "circular"}}}
	fs, err := LoadFeeders(tt, dir, 5)
	if err != nil {
		t.Fatal(err)
	}
	q := fs["q"]
	for i := 0; i < 3; i++ {
		if row, ok := q.Next(1); !ok || row["email"] == "" {
			t.Fatalf("queue row %d", i)
		}
	}
	if _, ok := q.Next(1); ok {
		t.Fatal("queue must run dry after 3 rows")
	}
	c := fs["c"]
	var order []string
	for i := 0; i < 7; i++ {
		row, _ := c.Next(0)
		order = append(order, row["name"])
	}
	if strings.Join(order, "|") != "A|B, Jr|C|A|B, Jr|C|A" {
		t.Fatalf("circular order %v", order)
	}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		row, _ := fs["r"].Next(0)
		seen[row["email"]] = true
	}
	if len(seen) != 3 {
		t.Fatalf("random should hit all rows, saw %v", seen)
	}
	row, _ := fs["j"].Next(0)
	if row["id"] != "1" || row["tag"] != "x" || strings.Join(fs["j"].Fields, ",") != "id,tag" {
		t.Fatalf("json row %v fields %v", row, fs["j"].Fields)
	}
	row["email"] = "mutated"
	row2, _ := q.Next(0) // exhausted; use circular to check copy semantics
	_ = row2
	a, _ := c.Next(0)
	a["email"] = "mutated"
	b, _ := c.Next(0)
	b2, _ := fs["c"].Next(0)
	if b["email"] == "mutated" || b2["email"] == "mutated" {
		t.Fatal("rows returned must be copies")
	}
}

func TestFeederRepeatableAndConcurrent(t *testing.T) {
	dir := writeFiles(t, map[string]string{"u.csv": "a\n1\n2\n3\n4\n5\n"})
	tt := &spec.Test{Feeders: []spec.Feeder{{Name: "r", File: "u.csv", Strategy: "random"}}}
	f1, _ := LoadFeeders(tt, dir, 42)
	f2, _ := LoadFeeders(tt, dir, 42)
	for i := 0; i < 20; i++ {
		x, _ := f1["r"].Next(0)
		y, _ := f2["r"].Next(0)
		if x["a"] != y["a"] {
			t.Fatal("same seed must give the same rows")
		}
	}
	tq := &spec.Test{Feeders: []spec.Feeder{{Name: "q", File: "u.csv", Strategy: "queue"}}}
	fq, _ := LoadFeeders(tq, dir, 1)
	done := make(chan string, 50)
	for g := 0; g < 10; g++ {
		go func() {
			for {
				r, ok := fq["q"].Next(0)
				if !ok {
					done <- ""
					return
				}
				done <- r["a"]
			}
		}()
	}
	got := map[string]int{}
	fin := 0
	for fin < 10 {
		if v := <-done; v == "" {
			fin++
		} else {
			got[v]++
		}
	}
	if len(got) != 5 {
		t.Fatalf("each row exactly once, got %v", got)
	}
	for k, n := range got {
		if n != 1 {
			t.Fatalf("row %s handed out %d times", k, n)
		}
	}
}

func TestFeederErrors(t *testing.T) {
	dir := writeFiles(t, map[string]string{"ragged.csv": "a,b\n1\n", "dup.csv": "a,a\n1,2\n", "empty.csv": "a,b\n", "bad.json": `{"a":1}`, "hole.json": `[{"a":1},{"b":2}]`, "badname.csv": "a b,c\n1,2\n"})
	for _, tc := range []struct{ file, frag string }{
		{"ragged.csv", "wrong number of fields"}, {"dup.csv", "twice"}, {"empty.csv", "no data rows"}, {"bad.json", "array of objects"},
		{"hole.json", "same keys"}, {"badname.csv", "must be letters"}, {"missing.csv", "file not found"}, {"../escape.csv", "outside"}, {"/etc/passwd", "relative"},
	} {
		_, err := LoadFeeders(&spec.Test{Feeders: []spec.Feeder{{Name: "f", File: tc.file}}}, dir, 1)
		if err == nil || !strings.Contains(err.Error(), tc.frag) {
			t.Errorf("%s: want %q got %v", tc.file, tc.frag, err)
		}
	}
	// a symlink that points outside the folder must not be followed
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "secret.csv"), []byte("a\n1\n"), 0o600)
	if err := os.Symlink(filepath.Join(out, "secret.csv"), filepath.Join(dir, "link.csv")); err == nil {
		if _, err := LoadFeeders(&spec.Test{Feeders: []spec.Feeder{{Name: "f", File: "link.csv"}}}, dir, 1); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("symlink escape: %v", err)
		}
	}
}

func TestCheckFeedersFindsWrongField(t *testing.T) {
	dir := writeFiles(t, map[string]string{"users.csv": "email,name\na@x.io,A\n"})
	tt := load(t, good)
	if errs := CheckFeeders(tt, dir); len(errs) != 0 {
		t.Fatalf("good feeder fields flagged: %v", errs)
	}
	tt.Scenarios[0].Steps[1].HTTP.Path = "/u/{{users.mail}}"
	errs := CheckFeeders(tt, dir)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "email, name") {
		t.Fatalf("want one error listing the real fields: %v", errs)
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	tt := load(t, good)
	b, err := Encode(tt)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Load("rt.yaml", strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	b2, _ := Encode(back)
	if string(b) != string(b2) {
		t.Fatalf("round trip differs:\n%s\n---\n%s", b, b2)
	}
	if errs := Validate(back); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestShippedExampleLoads(t *testing.T) {
	tt, err := LoadFile("../../examples/local.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if errs := Validate(tt); len(errs) != 0 {
		t.Fatal(errs)
	}
	if strings.Contains(strings.ToLower(tt.Target.BaseURL), "duoforge") || !strings.Contains(tt.Target.BaseURL, "localhost") {
		t.Fatal("examples may only target localhost")
	}
}

func TestAllShippedExamples(t *testing.T) {
	files, _ := filepath.Glob("../../examples/*.yaml")
	if len(files) < 3 {
		t.Fatalf("expected the shipped examples, found %v", files)
	}
	for _, f := range files {
		tt, err := LoadFile(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if errs := Validate(tt); len(errs) != 0 {
			t.Errorf("%s: %v", f, errs)
		}
		if errs := CheckFeeders(tt, filepath.Dir(f)); len(errs) != 0 {
			t.Errorf("%s: %v", f, errs)
		}
		if strings.Contains(strings.ToLower(tt.Target.BaseURL), "duoforge") {
			t.Errorf("%s: examples must never target that site", f)
		}
		if filepath.Base(f) != "refused.yaml" && !strings.Contains(tt.Target.BaseURL, "localhost") { // refused.yaml demonstrates the safety refusal
			t.Errorf("%s: examples may only target localhost", f)
		}
	}
}

func TestNewSpecFieldsValidatedThenRefused(t *testing.T) {
	src := `
name: x
target: {base_url: 'http://localhost:1', retries: -1, ip_family: "5", tls: {min_version: "1.0", cert_file: c.pem}}
auth: {kind: basic, user: u}
metrics: [{name: cart_size, kind: trend}, {name: cart_size, kind: bogus}]
scenarios:
  - name: s
    weight: -1
    workload: {model: closed, vus: 1, duration: 1s}
    steps:
      - name: a
        http: {path: /, body: x, form: {k: v}, multipart: [{name: f}]}
        record: [{metric: nope, from: body_json}]
        extract: [{var: v, from: header, expr: x, required: true, default: d}]
thresholds: [{metric: cart_size, agg: p95, op: "<", value: 1}]
`
	_, err := Load("t.yaml", strings.NewReader(src))
	if err == nil {
		t.Fatal("expected problems")
	}
	for _, want := range []string{"retries", "ip_family", "min_version", "cert_file and key_file", "auth: kind basic needs password",
		"declared twice", "kind \"bogus\"", "weight cannot be negative", "only one of body, form", "set exactly one of value or file",
		"not declared under metrics", "from body_json needs expr", "required and default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "cart_size, agg") || strings.Contains(err.Error(), "metric \"cart_size\" is not one of") {
		t.Errorf("a declared custom metric must be accepted in a threshold:\n%v", err)
	}
}

func TestEveryParsedFieldRuns(t *testing.T) {
	// warmup was refused by name until the engine implemented it; a test that
	// uses it must now load.
	if _, err := Load("t.yaml", strings.NewReader(base+"warmup: 100ms\n")); err != nil {
		t.Fatal(err)
	}
}

func TestURLEncodeFunction(t *testing.T) {
	env := Env{Lookup: func(n string) (string, bool) {
		if n == "f.term" {
			return "red lamp&x=1", true
		}
		return "", false
	}}
	got, err := Render("/search?q={{urlencode f.term}}", env)
	if err != nil || got != "/search?q=red+lamp%26x%3D1" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Render("{{urlencode nope}}", env); err == nil {
		t.Fatal("unset variable must error")
	}
	refs, err := Refs("{{urlencode f.term}}")
	if err != nil || len(refs) != 1 || refs[0] != "f.term" {
		t.Fatalf("%v %v", refs, err)
	}
}

// pendingExamplesValid checks the drafts under examples-pending: they must be
// valid except for the "does not run it yet" refusals.
func TestPendingExamplesAreOtherwiseValid(t *testing.T) {
	files, _ := filepath.Glob("../../examples-pending/*.yaml")
	for _, f := range files {
		_, err := LoadFile(f)
		if err == nil {
			continue // implemented since: it loads, even better
		}
		for _, line := range strings.Split(err.Error(), "\n") {
			l := strings.TrimSpace(line)
			if strings.HasPrefix(l, "- ") && !strings.Contains(l, "does not run it yet") {
				t.Errorf("%s: %s", f, l)
			}
		}
	}
}

func TestWeightedFollowerNeedsNoWorkload(t *testing.T) {
	ok := "name: w\ntarget: {base_url: 'http://localhost:1'}\nscenarios:\n" +
		"  - {name: a, weight: 80, workload: {model: closed, vus: 4, duration: 5s}, steps: [{name: x, http: {path: /}}]}\n" +
		"  - {name: b, weight: 20, steps: [{name: y, http: {path: /}}]}\n"
	if _, err := Load("t.yaml", strings.NewReader(ok)); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(ok, "weight: 20,", "weight: 20, workload: {model: closed, vus: 1, duration: 1s},", 1)
	if _, err := Load("t.yaml", strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "remove the workload here") {
		t.Fatalf("a follower with its own workload must be refused, got %v", err)
	}
}

func TestValidateGraphQLAndGRPC(t *testing.T) {
	good := loadRaw(t, `
name: t
target: {base_url: "http://127.0.0.1:9"}
scenarios:
  - name: a
    workload: {model: closed, vus: 1, iterations: 1}
    steps:
      - name: q
        graphql: {query: "query GetUser($id: ID!) { user(id: $id) { id } }", variables: {id: "u1"}, operation_name: GetUser}
      - name: g
        grpc: {rpc: pkg.v1.Echo/Unary, message: '{"text":"hi"}', metadata: {authorization: "Bearer {{token}}"}}
        checks: [{kind: status, value: "0"}]
      - name: gs
        grpc: {rpc: pkg.v1.Echo/Bidi, stream: bidi, messages: ['{"text":"a"}'], max_recv: 5}
vars: {token: t}
`)
	if errs := Validate(good); len(errs) != 0 {
		t.Fatalf("valid graphql/grpc test: %v", errs)
	}

	cases := []struct {
		name, step, want string
	}{
		{"multi-op needs operation_name",
			`{name: s, graphql: {query: "query A { a } query B { b }"}}`, "operation_name is required"},
		{"operation_name must exist",
			`{name: s, graphql: {query: "query A { a }", operation_name: B}}`, `operation_name "B" is not one of the operations`},
		{"query required",
			`{name: s, graphql: {path: "/g"}}`, "graphql.query is required"},
		{"two protocol blocks",
			`{name: s, http: {path: "/"}, graphql: {query: "{ a }"}}`, "one protocol block only"},
		{"rpc required",
			`{name: s, grpc: {message: "{}"}}`, "grpc.rpc is required"},
		{"rpc shape",
			`{name: s, grpc: {rpc: Echo/Unary}}`, "not a fully qualified package.Service/Method"},
		{"bad stream",
			`{name: s, grpc: {rpc: pkg.v1.Echo/Unary, stream: sideways}}`, "not server, client or bidi"},
		{"client stream needs messages",
			`{name: s, grpc: {rpc: pkg.v1.Echo/Client, stream: client}}`, "needs at least one entry in messages"},
		{"message json must parse",
			`{name: s, grpc: {rpc: pkg.v1.Echo/Unary, message: "{bad"}}`, "is not a JSON object"},
		{"grpc status codes are 0-16",
			`{name: s, grpc: {rpc: pkg.v1.Echo/Unary}, checks: [{kind: status, value: "17"}]}`, "must be a status code"},
		{"http status 0 is not a code",
			`{name: s, http: {path: "/"}, checks: [{kind: status, value: "0"}]}`, "must be a status code such as 200"},
		{"max_recv only on recv streams",
			`{name: s, grpc: {rpc: pkg.v1.Echo/Unary, max_recv: 2}}`, "max_recv only applies to server and bidi"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tt := loadRaw(t, `
name: t
target: {base_url: "http://127.0.0.1:9"}
scenarios:
  - name: a
    workload: {model: closed, vus: 1, iterations: 1}
    steps:
      - `+c.step+`
`)
			errs := Validate(tt)
			if len(errs) == 0 {
				t.Fatalf("no error, want one containing %q", c.want)
			}
			joined := ""
			for _, e := range errs {
				joined += e.Error() + "\n"
			}
			if !strings.Contains(joined, c.want) {
				t.Fatalf("errors %q, want one containing %q", joined, c.want)
			}
		})
	}
}
