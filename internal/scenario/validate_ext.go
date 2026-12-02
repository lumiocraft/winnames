package scenario

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// MaxBodyFileBytes bounds one body_file or multipart file.
const MaxBodyFileBytes = 16 << 20

// validateExtensions checks the fields that were added to the spec after the
// first scripting layer: setup and teardown, custom metrics, auth, warmup, the
// target tuning knobs and the per-scenario and per-step options. It reports a
// wrong value first and then, last, every feature this build does not run yet,
// so a file never has a field silently ignored.
func validateExtensions(v *vErr, t *spec.Test, vars, feeders map[string]bool) {
	metrics := map[string]string{}
	for i, m := range t.Metrics {
		at := fmt.Sprintf("metrics[%d]", i)
		if !identRe.MatchString(m.Name) {
			v.add("%s: name %q must be letters, digits and _ and not start with a digit", at, m.Name)
		}
		if _, dup := metrics[m.Name]; dup {
			v.add("%s: metric %q is declared twice", at, m.Name)
		}
		switch m.Kind {
		case "counter", "gauge", "rate", "trend":
		default:
			v.add("%s: kind %q is not counter, gauge, rate or trend", at, m.Kind)
		}
		if _, ok := metricAggs[m.Name]; ok {
			v.add("%s: %q is a built-in metric name", at, m.Name)
		}
		metrics[m.Name] = m.Kind
	}
	if t.Warmup < 0 {
		v.add("warmup cannot be negative")
	}
	if t.Auth != nil {
		validateAuth(v, t.Auth)
	}
	tg := t.Target
	if tg.MaxRedirects < 0 || tg.Retries < 0 || tg.MaxDials < 0 {
		v.add("target: max_redirects, retries and max_dials cannot be negative")
	}
	if tg.MaxRedirects > 0 && tg.FollowRedirects != nil && !*tg.FollowRedirects {
		v.add("target.max_redirects: has no effect when follow_redirects is false")
	}
	switch tg.AcceptEncoding {
	case "", "gzip", "deflate", "br", "identity":
	default:
		v.add("target.accept_encoding: %q is not gzip, deflate, br or identity", tg.AcceptEncoding)
	}
	switch tg.IPFamily {
	case "", "4", "6", "any":
	default:
		v.add("target.ip_family: %q is not 4, 6 or any", tg.IPFamily)
	}
	for host, ip := range tg.Resolve {
		if host == "" || ip == "" {
			v.add("target.resolve: needs host: ip pairs, got %q: %q", host, ip)
		}
	}
	if tg.TLS != nil {
		switch tg.TLS.MinVersion {
		case "", "1.2", "1.3":
		default:
			v.add("target.tls.min_version: %q is not 1.2 or 1.3", tg.TLS.MinVersion)
		}
		if (tg.TLS.CertFile == "") != (tg.TLS.KeyFile == "") {
			v.add("target.tls: cert_file and key_file go together")
		}
	}
	// setup and teardown are plain step lists
	for _, grp := range []struct {
		name  string
		steps []spec.Step
	}{{"setup", t.Setup}, {"teardown", t.Teardown}} {
		seen := map[string]bool{}
		for i, st := range grp.steps {
			at := fmt.Sprintf("%s[%d]", grp.name, i)
			if st.Name == "" {
				v.add("%s: name is required", at)
			} else if seen[st.Name] {
				v.add("%s: step name %q is used twice", at, st.Name)
			}
			seen[st.Name] = true
			if st.HTTP == nil || st.HTTP.Path == "" {
				v.add("%s: only http steps with a path are allowed in %s", at, grp.name)
			}
			if st.WS != nil || (st.Protocol != "" && st.Protocol != "http") {
				v.add("%s: ws steps are not allowed in %s", at, grp.name)
			}
			if st.Group != "" || len(st.Record) > 0 {
				v.add("%s: group and record are not available in %s", at, grp.name)
			}
		}
	}
	for _, sc := range t.Scenarios {
		where := fmt.Sprintf("scenario %q", sc.Name)
		if sc.Weight < 0 {
			v.add("%s: weight cannot be negative", where)
		}
		if sc.GracefulStop < 0 || sc.Pacing < 0 {
			v.add("%s: graceful_stop and pacing cannot be negative", where)
		}
		for k := range sc.Env {
			if !identRe.MatchString(k) {
				v.add("%s env: name %q must be letters, digits and _ and not start with a digit", where, k)
			}
		}
		if sc.Pacing.D() > 0 && sc.Workload.Model == "open" {
			v.add("%s: pacing belongs to the closed model; an open workload already sets the rate", where)
		}
		if sc.GracefulStop.D() > time.Hour {
			v.add("%s: graceful_stop %s is longer than an hour", where, sc.GracefulStop.D())
		}
		for _, st := range sc.Steps {
			at := fmt.Sprintf("%s step %q", where, st.Name)
			for j, r := range st.Record {
				ra := fmt.Sprintf("%s record[%d]", at, j)
				kind, ok := metrics[r.Metric]
				if !ok {
					v.add("%s: metric %q is not declared under metrics", ra, r.Metric)
				}
				switch r.From {
				case "body_json", "header":
					if r.Expr == "" {
						v.add("%s: from %s needs expr", ra, r.From)
					}
				case "duration", "size", "status":
				case "count":
					if ok && kind != "counter" && kind != "rate" {
						v.add("%s: from count only fits a counter or rate metric", ra)
					}
				default:
					v.add("%s: from %q is not body_json, header, duration, size, status or count", ra, r.From)
				}
			}
			for j, e := range st.Extract {
				if e.Required && e.Default != "" {
					v.add("%s extract[%d]: required and default cannot be combined", at, j)
				}
			}
			if st.Include != "" && (st.HTTP != nil || st.WS != nil) {
				v.add("%s: include replaces the step body, remove http or ws", at)
			}
			if st.Include != "" && (strings.HasPrefix(st.Include, "/") || strings.Contains(st.Include, "..")) {
				v.add("%s: include must be a path inside the test file's folder", at)
			}
		}
	}
	// weighted scenarios share the leader's workload; a follower with its own is a mistake
	leader := spec.WeightedLeader(t)
	for i, sc := range t.Scenarios {
		if leader >= 0 && i != leader && sc.Weight > 0 && !emptyWorkload(sc.Workload) {
			v.add("scenario %q: weighted scenarios share the workload of %q, remove the workload here", sc.Name, t.Scenarios[leader].Name)
		}
	}
	if t.Warmup.D() > 0 {
		var longest time.Duration
		for i, sc := range t.Scenarios {
			if spec.IsWeightedFollower(t, i) {
				continue
			}
			w := sc.Workload
			l := w.Duration.D()
			if len(w.Stages) > 0 {
				l = spec.StagesLength(w)
			}
			if w.Iterations > 0 && l == 0 {
				l = t.Warmup.D() + time.Second // length unknown: do not refuse
			}
			if l+w.StartAfter.D() > longest {
				longest = l + w.StartAfter.D()
			}
		}
		if longest <= t.Warmup.D() {
			v.add("warmup (%s) is not shorter than the longest scenario: every sample would be discarded", t.Warmup)
		}
	}
	// files a step refers to must exist, be small enough and stay in the test folder
	checkFiles := func(where string, steps []spec.Step) {
		for _, st := range steps {
			if st.HTTP == nil {
				continue
			}
			at := fmt.Sprintf("%s step %q", where, st.Name)
			one := func(rel string) {
				full, err := spec.ResolvePath(t.BaseDir, rel)
				if err != nil {
					v.add("%s: %v", at, err)
					return
				}
				fi, err := os.Stat(full)
				switch {
				case err != nil:
					v.add("%s: cannot read %s: %v", at, rel, err)
				case fi.IsDir():
					v.add("%s: %s is a directory", at, rel)
				case fi.Size() > MaxBodyFileBytes:
					v.add("%s: %s is larger than %d MB", at, rel, MaxBodyFileBytes>>20)
				}
			}
			if st.HTTP.BodyFile != "" {
				one(st.HTTP.BodyFile)
			}
			for _, p := range st.HTTP.Multipart {
				if p.File != "" {
					one(p.File)
				}
			}
		}
	}
	checkFiles("setup", t.Setup)
	checkFiles("teardown", t.Teardown)
	for _, sc := range t.Scenarios {
		checkFiles(fmt.Sprintf("scenario %q", sc.Name), sc.Steps)
	}
	for _, n := range t.Unsupported() {
		v.add("%s is in the spec but this build does not run it yet", n)
	}
}

func emptyWorkload(w spec.Workload) bool {
	return w.Model == "" && w.VUs == 0 && w.Duration == 0 && w.Rate == 0 && w.TimeUnit == 0 && w.PreallocVUs == 0 &&
		w.VUPool == 0 && len(w.Stages) == 0 && w.Profile == "" && w.Iterations == 0 && !w.PerVU && w.StartAfter == 0
}

func validateAuth(v *vErr, a *spec.Auth) {
	need := func(field, val string) {
		if val == "" {
			v.add("auth: kind %s needs %s", a.Kind, field)
		}
	}
	switch a.Kind {
	case "bearer":
		need("token", a.Token)
	case "basic":
		need("user", a.User)
		need("password", a.Password)
	case "api_key":
		need("header", a.Header)
		need("token", a.Token)
	case "oauth2_client_credentials":
		need("token_url", a.TokenURL)
		need("client_id", a.ClientID)
		need("client_secret", a.Secret)
	case "":
		v.add("auth: kind is required (bearer, basic, api_key or oauth2_client_credentials)")
	default:
		v.add("auth: kind %q is not bearer, basic, api_key or oauth2_client_credentials", a.Kind)
	}
}
