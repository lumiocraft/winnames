package importer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lumiocraft/classload/internal/spec"
)

// Result is what an import produces: the test plus everything the user
// should read before running it.
type Result struct {
	Test     *spec.Test
	Warnings []string
	Env      []string // placeholders to set in the environment (credentials)
}

var envPlaceholder = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.\-]+)\s*\}\}`)

var envRefRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ph turns the internal ${NAME} form into the engine's {{NAME}} form.
func ph(s string) string { return envRefRe.ReplaceAllString(s, "{{$1}}") }

func thinkOf(d time.Duration) *spec.Think {
	if d <= 0 {
		return nil
	}
	return &spec.Think{Kind: "fixed", Min: spec.Duration(d), Max: spec.Duration(d), Mean: spec.Duration(d)}
}

// toSpec converts the importer model into a spec.Test. baseURL is optional.
// Without it, Target.BaseURL is set only when every source origin is
// loopback; otherwise it stays empty and the test refuses to run until the
// user sets it on purpose.
func toSpec(sc *Scenario, baseURL string) (*Result, error) {
	res := &Result{Env: sc.Env}
	for _, w := range sc.Warnings {
		res.Warnings = append(res.Warnings, ph(w))
	}
	nw := len(res.Warnings)
	t := &spec.Test{Name: sc.Name, Vars: map[string]string{}}
	if t.Name == "" {
		t.Name = "imported-" + sc.Source
	}
	primary := ""
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("base url %q must be an http or https URL", baseURL)
		}
		if IsExcludedHost(u.Hostname()) {
			return nil, &ExcludedError{Host: u.Hostname()}
		}
		primary = strings.TrimRight(baseURL, "/")
		if !IsLoopbackHost(u.Hostname()) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("target.base_url is %s because you passed it. For a non-local target classload also needs safety.i_own_this, safety.host, --yes and an allowlist. None were written for you.", primary))
		}
	}
	// primary origin variable: BASE_URL
	for _, v := range sc.Variables {
		if v.Name == "BASE_URL" {
			if primary == "" {
				primary = v.Value // loopback default or empty
			}
		} else {
			t.Vars[v.Name] = v.Value
		}
	}
	t.Target.BaseURL = primary
	if primary == "" {
		res.Warnings = append(res.Warnings, "target.base_url is EMPTY on purpose. Set it to a system you own, or pass a base url to the import.")
	}
	for _, e := range sc.Env {
		if _, ok := t.Vars[e]; !ok {
			t.Vars[e] = ""
		}
	}
	if len(t.Vars) == 0 {
		t.Vars = nil
	}
	s := spec.Scenario{Name: "journey", Workload: spec.Workload{Model: "closed", VUs: 1, Duration: spec.Duration(10 * time.Second)}}
	for _, st := range sc.Steps {
		path := st.URL
		path = strings.Replace(path, "${BASE_URL}", "", 1)
		if path == "" {
			path = "/"
		}
		out := spec.Step{Name: st.Name, Protocol: "http", Extract: st.Extracts, Think: thinkOf(st.Think)}
		h := &spec.HTTPStep{Method: st.Method, Path: ph(path), Body: ph(st.Body)}
		if len(st.Headers) > 0 {
			h.Headers = map[string]string{}
			for _, hd := range st.Headers {
				if old, ok := h.Headers[hd.Name]; ok {
					res.Warnings = append(res.Warnings, fmt.Sprintf("step %q: header %s appears twice. Values were joined with a comma.", st.Name, hd.Name))
					h.Headers[hd.Name] = old + ", " + ph(hd.Value)
				} else {
					h.Headers[hd.Name] = ph(hd.Value)
				}
			}
		}
		if st.BodyFile != "" {
			res.Warnings = append(res.Warnings, fmt.Sprintf("step %q: the body came from the file %q. It was not read or copied. Put the content in the body or a feeder.", st.Name, st.BodyFile))
		}
		out.HTTP = h
		if st.ExpectStatus != 0 {
			out.Checks = append(out.Checks, spec.Check{Kind: "status", Value: strconv.Itoa(st.ExpectStatus)})
		}
		s.Steps = append(s.Steps, out)
	}
	if len(s.Steps) == 0 {
		return nil, errors.New("the input holds no requests that can be imported")
	}
	t.Scenarios = []spec.Scenario{s}
	res.Test = t
	sort.Strings(res.Warnings[nw:])
	return res, nil
}

// YAML renders the result as a test file: warnings first as comments.
func (r *Result) YAML() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# Imported by classload. Read the notes below before you run it.\n")
	for _, w := range r.Warnings {
		for _, line := range strings.Split(w, "\n") {
			b.WriteString("# - " + line + "\n")
		}
	}
	if len(r.Env) > 0 {
		b.WriteString("# Credentials were NOT copied. Set these in the environment: " + strings.Join(r.Env, ", ") + "\n")
	}
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(r.Test); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func readAll(r io.Reader) ([]byte, error) {
	const max = 256 << 20
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if len(data) > max {
		return nil, errors.New("input is larger than 256 MB")
	}
	return data, nil
}

// Convert runs a named importer and returns the test with its warnings.
// Format is har, curl, openapi or postman.
func Convert(format string, r io.Reader, baseURL string, opt Options) (*Result, error) {
	data, err := readAll(r)
	if err != nil {
		return nil, err
	}
	var sc *Scenario
	switch format {
	case "har":
		sc, err = FromHAR(data, opt)
	case "curl":
		sc, err = FromCurl(string(data), opt)
	case "openapi":
		sc, err = FromOpenAPI(data, opt)
	case "postman":
		sc, err = FromPostman(data, opt)
	default:
		return nil, fmt.Errorf("unknown import format %q (use har, curl, openapi or postman)", format)
	}
	if err != nil {
		return nil, err
	}
	return toSpec(sc, baseURL)
}

type fmtImporter string

func (f fmtImporter) Name() string { return string(f) }
func (f fmtImporter) Import(r io.Reader, baseURL string) (*spec.Test, error) {
	res, err := Convert(string(f), r, baseURL, Options{})
	if err != nil {
		return nil, err
	}
	return res.Test, nil
}

func init() {
	for _, n := range []string{"har", "curl", "openapi", "postman"} {
		Register(fmtImporter(n))
	}
}
