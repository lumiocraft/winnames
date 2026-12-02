package scenario

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true, "OPTIONS": true}

// Metric -> allowed aggregations.
var metricAggs = map[string][]string{
	"http_req_duration":         {"p50", "p90", "p95", "p99", "p999", "avg", "min", "max"},
	"http_req_failed":           {"rate", "count"},
	"http_reqs":                 {"rate", "count"},
	"iterations":                {"rate", "count"},
	"checks":                    {"rate"},
	"http_req_service_duration": {"p50", "p90", "p95", "p99", "p999", "avg", "min", "max"},
	"dropped_iterations":        {"count"},
	"dropped":                   {"count"},
	"dropped_rate":              {"rate"},
	"group_duration":            {"p50", "p90", "p95", "p99", "p999", "avg", "min", "max"},
	"group_failed":              {"rate", "count"},
}

// groupMetrics judge group (transaction) results; their threshold step names a group.
var groupMetrics = map[string]bool{"group_duration": true, "group_failed": true}

// Aggregations per custom metric kind.
var customAggs = map[string][]string{
	"counter": {"count", "rate"}, "gauge": {"avg", "min", "max"}, "rate": {"rate"},
	"trend": {"p50", "p90", "p95", "p99", "p999", "avg", "min", "max"},
}

type vErr struct{ errs []error }

func (v *vErr) add(format string, a ...any) { v.errs = append(v.errs, fmt.Errorf(format, a...)) }

// Validate returns every problem found, not just the first, each saying where
// it is and how to fix it. It works on a test before or after ExpandPresets.
// An empty result means the test can be handed to safety.Check and the engine.
func Validate(t *spec.Test) []error {
	v := &vErr{}
	if t == nil {
		return []error{fmt.Errorf("no test")}
	}
	validateTarget(v, t)
	vars := map[string]bool{}
	for k := range t.Vars {
		if !identRe.MatchString(k) {
			v.add("vars: name %q must be letters, digits and _ and not start with a digit", k)
		}
		if IsBuiltin(k) {
			v.add("vars: %q is a built-in name, pick another", k)
		}
		vars[k] = true
	}
	// values extracted in setup are shared variables for every scenario
	for _, st := range t.Setup {
		for _, e := range st.Extract {
			vars[e.Var] = true
		}
	}
	feeders := map[string]bool{}
	for i, f := range t.Feeders {
		if !identRe.MatchString(f.Name) {
			v.add("feeders[%d]: name %q must be letters, digits and _ and not start with a digit", i, f.Name)
		}
		if feeders[f.Name] {
			v.add("feeders: name %q is used twice", f.Name)
		}
		if vars[f.Name] {
			v.add("feeders: %q is also a variable name", f.Name)
		}
		feeders[f.Name] = true
		if f.File == "" {
			v.add("feeder %q: file is required", f.Name)
		}
		if f.Format != "" && f.Format != "csv" && f.Format != "json" {
			v.add("feeder %q: format %q is not csv or json", f.Name, f.Format)
		}
		if f.Strategy != "" && f.Strategy != "queue" && f.Strategy != "circular" && f.Strategy != "random" {
			v.add("feeder %q: strategy %q is not queue, circular or random", f.Name, f.Strategy)
		}
	}
	// variables a setup step extracts are shared with every scenario
	for _, st := range t.Setup {
		for _, e := range st.Extract {
			vars[e.Var] = true
		}
	}
	if len(t.Scenarios) == 0 {
		v.add("scenarios: add at least one scenario")
	}
	names := map[string]bool{}
	stepNames := map[string]map[string]bool{}
	for i, sc := range t.Scenarios {
		where := fmt.Sprintf("scenario %q", sc.Name)
		if sc.Name == "" {
			where = fmt.Sprintf("scenarios[%d]", i)
			v.add("%s: name is required", where)
		} else if names[sc.Name] {
			v.add("%s: name is used twice", where)
		}
		names[sc.Name] = true
		if !spec.IsWeightedFollower(t, i) {
			validateWorkload(v, where, sc.Workload)
		}
		validateThink(v, where+" think", sc.Think)
		scVars := map[string]bool{}
		for k := range vars {
			scVars[k] = true
		}
		for k := range sc.Env {
			scVars[k] = true
		}
		stepNames[sc.Name] = validateSteps(v, where, sc, scVars, feeders)
	}
	validateThresholds(v, t, stepNames)
	validateExtensions(v, t, vars, feeders)
	return v.errs
}

func validateTarget(v *vErr, t *spec.Test) {
	if t.Name == "" {
		v.add("name: give the test a name, it labels reports and run history")
	}
	if t.Target.BaseURL == "" {
		v.add("target.base_url: required, for example http://localhost:8787")
		return
	}
	u, err := url.Parse(t.Target.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		v.add("target.base_url: %q must look like http://host:port or https://host", t.Target.BaseURL)
	} else if u.User != nil {
		v.add("target.base_url: do not put a user name or password in the URL, use the auth: block (bearer, basic or api_key with ${VAR})")
	}
	if t.Target.RequestTimeout.D() < 0 || t.Target.MaxConnsPerHost < 0 {
		v.add("target: request_timeout and max_conns_per_host cannot be negative")
	}
}

func validateWorkload(v *vErr, where string, w spec.Workload) {
	pos := func(name string, ok bool) {
		if !ok {
			v.add("%s workload: %s must be greater than 0", where, name)
		}
	}
	for i, s := range w.Stages {
		if s.Duration.D() <= 0 {
			v.add("%s workload.stages[%d]: duration must be greater than 0", where, i)
		}
		if s.Target < 0 {
			v.add("%s workload.stages[%d]: target cannot be negative", where, i)
		}
	}
	if w.Profile != "" {
		switch w.Profile {
		case "spike", "soak", "stress", "breakpoint":
		default:
			v.add("%s workload: unknown profile %q (use spike, soak, stress or breakpoint)", where, w.Profile)
		}
	}
	if math.IsNaN(w.Rate) || math.IsInf(w.Rate, 0) {
		v.add("%s workload: rate must be a finite number", where)
	}
	if math.IsNaN(w.ArrivalPhase) || math.IsInf(w.ArrivalPhase, 0) || w.ArrivalPhase < 0 || w.ArrivalPhase >= 1 {
		v.add("%s workload: arrival_phase must be a number from 0 up to (not including) 1", where)
	}
	timed := len(w.Stages) > 0 || w.Iterations > 0
	switch w.Model {
	case "closed":
		if len(w.Stages) == 0 {
			pos("vus", w.VUs > 0)
			if w.Iterations == 0 {
				pos("duration", w.Duration.D() > 0)
			}
		}
		if w.Rate != 0 || w.PreallocVUs != 0 || w.VUPool != 0 {
			v.add("%s workload: rate, prealloc_vus and vu_pool belong to the open model; a closed workload sets vus", where)
		}
	case "open":
		if len(w.Stages) == 0 {
			if w.Rate <= 0 {
				v.add("%s workload: rate must be greater than 0 (iterations per time_unit)", where)
			}
			// An open workload is paced by the clock, so it always needs a
			// duration; iterations only caps the count inside that time.
			pos("duration", w.Duration.D() > 0)
		}
		if w.VUs != 0 {
			v.add("%s workload: vus belongs to the closed model; an open workload sets rate (and optionally vu_pool)", where)
		}
		if w.PreallocVUs < 0 || w.VUPool < 0 || (w.VUPool > 0 && w.PreallocVUs > w.VUPool) {
			v.add("%s workload: prealloc_vus must be between 0 and vu_pool", where)
		}
		if w.TimeUnit.D() < 0 {
			v.add("%s workload: time_unit cannot be negative", where)
		}
		if w.TimeUnit.D() > 0 && w.TimeUnit.D() < time.Millisecond {
			v.add("%s workload: time_unit %s is too small", where, w.TimeUnit.D())
		}
	case "":
		v.add("%s workload: model is required (closed or open)", where)
	default:
		v.add("%s workload: model %q is not closed or open", where, w.Model)
	}
	_ = timed
	if w.Iterations < 0 {
		v.add("%s workload: iterations cannot be negative", where)
	}
	if w.PerVU && (w.Iterations == 0 || w.Model != "closed") {
		v.add("%s workload: per_vu only makes sense for a closed workload with iterations set", where)
	}
	if w.Iterations > 0 && len(w.Stages) > 0 {
		v.add("%s workload: iterations and stages cannot be combined, pick one way to end the workload", where)
	}
	if w.StartAfter.D() < 0 {
		v.add("%s workload: start_after cannot be negative", where)
	}
	if w.VUs < 0 {
		v.add("%s workload: vus cannot be negative", where)
	}
}

// validStatusCode: HTTP steps take 100-599, gRPC steps a code from 0 to 16.
func validStatusCode(proto string, n int) bool {
	if proto == "grpc" {
		return n >= 0 && n <= 16
	}
	return n >= 100 && n <= 599
}

func statusExample(proto string) string {
	if proto == "grpc" {
		return "0"
	}
	return "200"
}

func validateThink(v *vErr, where string, t spec.Think) {
	switch t.Kind {
	case "", "none":
	case "fixed":
		if t.Mean.D() <= 0 && t.Min.D() <= 0 {
			v.add("%s: kind fixed needs mean (or min) greater than 0", where)
		}
	case "uniform":
		if t.Max.D() <= 0 || t.Min.D() < 0 || t.Max < t.Min {
			v.add("%s: kind uniform needs min >= 0 and max >= min, with max > 0", where)
		}
	case "normal":
		if t.Mean.D() <= 0 || t.Stddev.D() < 0 {
			v.add("%s: kind normal needs mean > 0 and stddev >= 0", where)
		}
		if t.Max.D() > 0 && t.Min > t.Max {
			v.add("%s: min is larger than max", where)
		}
	case "exponential":
		if t.Mean.D() <= 0 {
			v.add("%s: kind exponential needs mean > 0", where)
		}
	default:
		v.add("%s: kind %q is not one of %s", where, t.Kind, strings.Join(ThinkKinds, ", "))
	}
}

func validateSteps(v *vErr, where string, sc spec.Scenario, vars, feeders map[string]bool) map[string]bool {
	steps := map[string]bool{}
	if len(sc.Steps) == 0 {
		v.add("%s: add at least one step", where)
	}
	// every extract anywhere in the scenario may define a variable: an earlier
	// iteration can set what a later one reads
	extracted := map[string]bool{}
	for _, st := range sc.Steps {
		for _, e := range st.Extract {
			extracted[e.Var] = true
		}
	}
	known := func(name string) bool {
		if vars[name] || extracted[name] || sc.Env[name] != "" {
			return true
		}
		if i := strings.IndexByte(name, '.'); i > 0 {
			return feeders[name[:i]]
		}
		return false
	}
	tmpl := func(at, s string) {
		refs, err := Refs(s)
		if err != nil {
			v.add("%s: %v", at, err)
			return
		}
		for _, r := range refs {
			if !known(r) {
				hint := ""
				if !strings.Contains(r, ".") {
					hint = " (define it under vars, extract it from an earlier response, or read a feeder field as feeder.field)"
				} else {
					hint = " (no feeder with that name is declared)"
				}
				v.add("%s: {{%s}} is not defined%s", at, r, hint)
			}
		}
	}
	for i, st := range sc.Steps {
		at := fmt.Sprintf("%s step %q", where, st.Name)
		if st.Name == "" {
			at = fmt.Sprintf("%s steps[%d]", where, i)
			v.add("%s: name is required", at)
		} else if steps[st.Name] {
			v.add("%s: step name is used twice", at)
		}
		steps[st.Name] = true
		extra := 0
		for _, set := range []bool{st.HTTP != nil, st.WS != nil, st.GraphQL != nil, st.GRPC != nil} {
			if set {
				extra++
			}
		}
		if extra > 1 {
			v.add("%s: a step takes one protocol block only (http, ws, graphql or grpc)", at)
		}
		switch st.Protocol {
		case "http", "":
			if st.HTTP == nil && st.Include != "" {
				if st.WS != nil || st.GraphQL != nil || st.GRPC != nil || len(st.Checks) > 0 || len(st.Extract) > 0 || st.Think != nil || len(st.Record) > 0 {
					v.add("%s: an include step keeps only name and group next to it (no ws, graphql, grpc, checks, extract, think or record)", at)
				}
			} else if st.HTTP == nil {
				v.add("%s: an http step needs an http: block with a path", at)
			} else {
				validateHTTP(v, at, st.HTTP, tmpl)
			}
		case "ws":
			if st.WS == nil {
				v.add("%s: a ws step needs a ws: block", at)
			} else {
				validateWS(v, at, st.WS, tmpl)
			}
		case "graphql":
			if st.GraphQL == nil {
				v.add("%s: a graphql step needs a graphql: block", at)
			} else {
				validateGraphQL(v, at, st.GraphQL, tmpl)
			}
		case "grpc":
			if st.GRPC == nil {
				v.add("%s: a grpc step needs a grpc: block", at)
			} else {
				validateGRPC(v, at, st.GRPC, tmpl)
			}
		default:
			v.add("%s: protocol %q is not http, ws, graphql or grpc", at, st.Protocol)
		}
		for j, e := range st.Extract {
			validateExtract(v, fmt.Sprintf("%s extract[%d]", at, j), e)
			if IsBuiltin(e.Var) {
				v.add("%s extract[%d]: %q is a built-in name, pick another", at, j, e.Var)
			}
		}
		for j, c := range st.Checks {
			validateCheck(v, fmt.Sprintf("%s checks[%d]", at, j), c, st.Protocol, tmpl)
		}
		if st.Think != nil {
			validateThink(v, at+" think", *st.Think)
		}
	}
	return steps
}

func validateHTTP(v *vErr, at string, h *spec.HTTPStep, tmpl func(string, string)) {
	if h.Method != "" && !httpMethods[strings.ToUpper(h.Method)] {
		v.add("%s: method %q is not one of GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS", at, h.Method)
	}
	if h.Path == "" {
		v.add("%s: http.path is required, for example /login", at)
	} else if !strings.HasPrefix(h.Path, "/") && !strings.HasPrefix(h.Path, "{{") &&
		!strings.HasPrefix(h.Path, "http://") && !strings.HasPrefix(h.Path, "https://") {
		v.add("%s: http.path %q must start with / (or be a full http(s) URL)", at, h.Path)
	}
	tmpl(at+" path", h.Path)
	tmpl(at+" body", h.Body)
	bodies := 0
	for _, on := range []bool{h.Body != "", len(h.Form) > 0, len(h.Multipart) > 0, h.BodyFile != ""} {
		if on {
			bodies++
		}
	}
	if bodies > 1 {
		v.add("%s: use only one of body, form, multipart and body_file", at)
	}
	if m := strings.ToUpper(h.Method); (m == "" || m == "GET" || m == "HEAD") && h.Body == "" &&
		(len(h.Form) > 0 || len(h.Multipart) > 0 || h.BodyFile != "") {
		v.add("%s: a GET or HEAD request cannot carry form, multipart or body_file", at)
	}
	for k, val := range h.Form {
		tmpl(at+" form "+k, val)
	}
	for j, p := range h.Multipart {
		pa := fmt.Sprintf("%s multipart[%d]", at, j)
		if p.Name == "" {
			v.add("%s: name is required", pa)
		}
		if (p.Value == "") == (p.File == "") {
			v.add("%s: set exactly one of value or file", pa)
		}
		tmpl(pa+" value", p.Value)
	}
	if h.BodyFile != "" {
		if filepath.IsAbs(h.BodyFile) || strings.Contains(filepath.ToSlash(filepath.Clean(h.BodyFile)), "../") {
			v.add("%s: body_file must be a path inside the test file's folder", at)
		}
	}
	for k, val := range h.Headers {
		if k == "" || strings.ContainsAny(k, " \t\r\n:") {
			v.add("%s: header name %q is not valid", at, k)
		}
		if strings.ContainsAny(val, "\r\n") {
			v.add("%s: header %s contains a line break", at, k)
		}
		tmpl(at+" header "+k, val)
	}
}

func validateWS(v *vErr, at string, w *spec.WSStep, tmpl func(string, string)) {
	switch w.Action {
	case "connect":
		if w.Path == "" {
			v.add("%s: ws connect needs a path", at)
		}
	case "send":
		if w.Message == "" {
			v.add("%s: ws send needs a message", at)
		}
	case "expect":
		if w.Timeout.D() < 0 {
			v.add("%s: timeout cannot be negative", at)
		}
	case "close":
	case "":
		v.add("%s: ws.action is required (connect, send, expect or close)", at)
	default:
		v.add("%s: ws action %q is not connect, send, expect or close", at, w.Action)
	}
	tmpl(at+" ws path", w.Path)
	tmpl(at+" ws message", w.Message)
}

func validateGraphQL(v *vErr, at string, g *spec.GraphQLStep, tmpl func(string, string)) {
	if g.Query == "" {
		v.add("%s: graphql.query is required", at)
	} else if !strings.Contains(g.Query, "{{") {
		names, anonymous := graphqlOperations(g.Query)
		n := len(names)
		if anonymous {
			n++
		}
		if n > 1 && g.OperationName == "" {
			v.add("%s: the document has %d operations, so graphql.operation_name is required", at, n)
		}
		if g.OperationName != "" && n > 0 {
			found := false
			for _, name := range names {
				if name == g.OperationName {
					found = true
				}
			}
			if !found {
				v.add("%s: operation_name %q is not one of the operations in the document (%s)", at, g.OperationName, strings.Join(names, ", "))
			}
		}
	}
	for name, val := range g.Variables {
		if strings.Contains(val, "{{") {
			continue
		}
		var anyv any
		if json.Unmarshal([]byte(val), &anyv) != nil {
			// A plain string is fine: it is sent as a JSON string.
			continue
		}
		_ = name
	}
	tmpl(at+" graphql path", g.Path)
	tmpl(at+" graphql query", g.Query)
	tmpl(at+" graphql operation_name", g.OperationName)
	for k, val := range g.Variables {
		tmpl(at+" graphql variables."+k, val)
	}
	for k, val := range g.Headers {
		tmpl(at+" graphql headers."+k, val)
	}
}

var graphqlOpRe = regexp.MustCompile(`\b(query|mutation|subscription)\s*([A-Za-z_][A-Za-z0-9_]*)?`)

// graphqlOperations lists the named operations in a GraphQL document and
// reports whether it holds an anonymous one. Comments and string literals are
// stripped first so a "query" inside a string does not count. Braces inside
// strings are a GraphQL corner this check does not try to parse; it is a
// sanity check, not a parser.
func graphqlOperations(doc string) (names []string, anonymous bool) {
	var b strings.Builder
	inStr := false
	for i := 0; i < len(doc); i++ {
		c := doc[i]
		switch {
		case inStr:
			if c == '\\' {
				i++
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '#':
			for i < len(doc) && doc[i] != '\n' {
				i++
			}
		default:
			b.WriteByte(c)
		}
	}
	clean := b.String()
	for _, m := range graphqlOpRe.FindAllStringSubmatch(clean, -1) {
		if m[2] == "" {
			anonymous = true
		} else {
			names = append(names, m[2])
		}
	}
	if len(names) == 0 && !anonymous && strings.HasPrefix(strings.TrimSpace(clean), "{") {
		anonymous = true
	}
	return names, anonymous
}

func validateGRPC(v *vErr, at string, g *spec.GRPCStep, tmpl func(string, string)) {
	if g.RPC == "" {
		v.add("%s: grpc.rpc is required (package.Service/Method)", at)
	} else if !strings.Contains(g.RPC, "{{") {
		parts := strings.Split(g.RPC, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !strings.Contains(parts[0], ".") {
			v.add("%s: grpc.rpc %q is not a fully qualified package.Service/Method", at, g.RPC)
		}
	}
	switch g.Stream {
	case "":
	case "server":
		if len(g.Messages) > 0 {
			v.add("%s: a server stream takes one message, use message not messages", at)
		}
	case "client", "bidi":
		if g.Message != "" {
			v.add("%s: a %s stream sends messages, not message", at, g.Stream)
		}
		if len(g.Messages) == 0 {
			v.add("%s: a %s stream needs at least one entry in messages", at, g.Stream)
		}
	default:
		v.add("%s: grpc.stream %q is not server, client or bidi", at, g.Stream)
	}
	if g.MaxRecv < 0 {
		v.add("%s: grpc.max_recv cannot be negative", at)
	}
	if g.MaxRecv > 10000 {
		// replies are collected into one JSON array in memory: cap the count
		v.add("%s: grpc.max_recv cannot exceed 10000", at)
	}
	if g.Stream != "server" && g.Stream != "bidi" && g.MaxRecv > 0 {
		v.add("%s: grpc.max_recv only applies to server and bidi streams", at)
	}
	for i, m := range appendMessages(g.Message, g.Messages) {
		if strings.Contains(m, "{{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(m), &obj); err != nil {
			v.add("%s: grpc message %d is not a JSON object: %v", at, i, err)
		} else if obj == nil && strings.TrimSpace(m) != "null" {
			v.add("%s: grpc message %d must be a JSON object", at, i)
		}
	}
	tmpl(at+" grpc rpc", g.RPC)
	tmpl(at+" grpc message", g.Message)
	for i, m := range g.Messages {
		tmpl(fmt.Sprintf("%s grpc messages[%d]", at, i), m)
	}
	for k, val := range g.Metadata {
		tmpl(at+" grpc metadata."+k, val)
	}
}

func appendMessages(first string, rest []string) []string {
	if first == "" {
		return rest
	}
	return append([]string{first}, rest...)
}

func validateExtract(v *vErr, at string, e spec.Extract) {
	if !identRe.MatchString(e.Var) {
		v.add("%s: var %q must be letters, digits and _ and not start with a digit", at, e.Var)
	}
	switch e.From {
	case "status":
	case "header", "cookie":
		if e.Expr == "" {
			v.add("%s: expr is the %s name", at, e.From)
		}
	case "body_json":
		if e.Expr == "" {
			v.add("%s: expr is the json path, for example data.token", at)
		} else if _, err := splitPath(e.Expr); err != nil {
			v.add("%s: %v", at, err)
		}
	case "body_regex":
		re, err := regexp.Compile(e.Expr)
		if err != nil {
			v.add("%s: regex does not compile: %v", at, err)
		} else if re.NumSubexp() != 1 {
			v.add("%s: the regex needs exactly one (group) around the value, it has %d", at, re.NumSubexp())
		}
	case "":
		v.add("%s: from is required (%s)", at, strings.Join(ExtractFrom, ", "))
	default:
		v.add("%s: from %q is not one of %s", at, e.From, strings.Join(ExtractFrom, ", "))
	}
}

func validateCheck(v *vErr, at string, c spec.Check, proto string, tmpl func(string, string)) {
	ok := false
	for _, k := range CheckKinds {
		if k == c.Kind {
			ok = true
		}
	}
	if !ok {
		v.add("%s: kind %q is not one of %s", at, c.Kind, strings.Join(CheckKinds, ", "))
		return
	}
	switch c.Kind {
	case "status":
		if n, err := strconv.Atoi(strings.TrimSpace(c.Value)); err != nil || !validStatusCode(proto, n) {
			v.add("%s: value must be a status code such as %s", at, statusExample(proto))
		}
	case "status_in":
		for _, p := range strings.Split(c.Value, ",") {
			p = strings.ToLower(strings.TrimSpace(p))
			n, err := strconv.Atoi(p)
			isClass := len(p) == 3 && p[1:] == "xx" && p[0] >= '1' && p[0] <= '5'
			if !isClass && (err != nil || !validStatusCode(proto, n)) {
				v.add("%s: %q in value is not a status code or a class like 2xx", at, p)
			}
		}
	case "latency_lt":
		if d, err := time.ParseDuration(strings.TrimSpace(c.Value)); err != nil || d <= 0 {
			v.add("%s: value must be a duration such as 300ms", at)
		}
	case "json_eq", "json_exists":
		if c.Expr == "" {
			v.add("%s: expr is the json path", at)
		}
	case "header_eq", "header_contains":
		if c.Expr == "" {
			v.add("%s: expr is the header name", at)
		}
	case "body_regex":
		if _, err := regexp.Compile(c.Value); err != nil {
			v.add("%s: regex does not compile: %v", at, err)
		}
	}
	tmpl(at+" value", c.Value)
}

func validateThresholds(v *vErr, t *spec.Test, steps map[string]map[string]bool) {
	for i, th := range t.Thresholds {
		at := fmt.Sprintf("thresholds[%d] (%s %s)", i, th.Metric, th.Agg)
		aggs, ok := metricAggs[th.Metric]
		if !ok {
			for _, m := range t.Metrics {
				if m.Name == th.Metric {
					aggs, ok = customAggs[m.Kind], true
				}
			}
		}
		if !ok {
			v.add("%s: metric %q is not one of %s", at, th.Metric, strings.Join(sortedKeys(metricAggs), ", "))
		} else {
			good := false
			for _, a := range aggs {
				if a == th.Agg {
					good = true
				}
			}
			if !good {
				v.add("%s: %s cannot be measured as %q, use one of %s", at, th.Metric, th.Agg, strings.Join(aggs, ", "))
			}
		}
		switch th.Op {
		case "<", "<=", ">", ">=", "==", "!=":
		default:
			v.add("%s: op %q is not <, <=, >, >=, == or !=", at, th.Op)
		}
		if th.Value < 0 {
			v.add("%s: value cannot be negative", at)
		}
		if groupMetrics[th.Metric] && th.Step != "" {
			// for a group threshold the step field names a group
			found := false
			for _, sc := range t.Scenarios {
				if th.Scenario != "" && sc.Name != th.Scenario {
					continue
				}
				for _, st := range sc.Steps {
					if st.Group == th.Step {
						found = true
					}
				}
			}
			if !found {
				v.add("%s: no group named %q", at, th.Step)
			}
		} else if th.Scenario != "" {
			m, ok := steps[th.Scenario]
			if !ok {
				v.add("%s: scenario %q does not exist", at, th.Scenario)
			} else if th.Step != "" && !m[th.Step] {
				v.add("%s: step %q is not in scenario %q", at, th.Step, th.Scenario)
			}
		} else if th.Step != "" {
			found := false
			for _, m := range steps {
				if m[th.Step] {
					found = true
				}
			}
			if !found {
				v.add("%s: no scenario has a step named %q", at, th.Step)
			}
		}
	}
	for _, sc := range t.Scenarios {
		if sc.Workload.Profile == "breakpoint" {
			has := false
			for _, th := range t.Thresholds {
				if th.AbortOn && (th.Scenario == "" || th.Scenario == sc.Name) {
					has = true
				}
			}
			if !has {
				v.add("scenario %q: the breakpoint profile needs a threshold with abort_on_fail: true, that is what stops the ramp and marks the knee", sc.Name)
			}
		}
	}
}

// CheckFeeders loads the feeder files (relative to baseDir) and reports every
// {{feeder.field}} that names a field the file does not have.
func CheckFeeders(t *spec.Test, baseDir string) []error {
	fs, err := LoadFeeders(t, baseDir, 1)
	if err != nil {
		return []error{err}
	}
	var out []error
	check := func(at, s string) {
		refs, _ := Refs(s)
		for _, r := range refs {
			i := strings.IndexByte(r, '.')
			if i < 0 {
				continue
			}
			f, ok := fs[r[:i]]
			if !ok {
				continue
			}
			found := false
			for _, n := range f.Fields {
				if n == r[i+1:] {
					found = true
				}
			}
			if !found {
				out = append(out, fmt.Errorf("%s: {{%s}} but feeder %q has the fields %s", at, r, r[:i], strings.Join(f.Fields, ", ")))
			}
		}
	}
	for _, sc := range t.Scenarios {
		for _, st := range sc.Steps {
			at := fmt.Sprintf("scenario %q step %q", sc.Name, st.Name)
			if st.HTTP != nil {
				check(at, st.HTTP.Path)
				check(at, st.HTTP.Body)
				for _, v := range st.HTTP.Headers {
					check(at, v)
				}
			}
			if st.WS != nil {
				check(at, st.WS.Path)
				check(at, st.WS.Message)
			}
			for _, c := range st.Checks {
				check(at, c.Value)
			}
		}
	}
	return out
}
