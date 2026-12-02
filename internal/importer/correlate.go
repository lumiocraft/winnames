package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/lumiocraft/classload/internal/spec"
)

type respInfo struct {
	status int
	mime   string
	body   string
}

// jsonLeaves collects string and number leaves of a JSON document with a
// JSONPath-like location ($.a.b[0].c).
func jsonLeaves(body string) map[string]string {
	out := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader([]byte(body)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return out
	}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				walk(c, path+"."+k)
			}
		case []any:
			for i, c := range x {
				if i > 2 {
					break
				}
				walk(c, path+"["+strconv.Itoa(i)+"]")
			}
		case string:
			if _, ok := out[x]; !ok || len(path) < len(out[x]) {
				out[x] = path
			}
		case json.Number:
			if _, ok := out[x.String()]; !ok {
				out[x.String()] = path
			}
		}
	}
	walk(v, "$")
	return out
}

// engineJSONPath turns $.a.b[0].c into a.b.0.c, the form spec.Extract uses.
func engineJSONPath(p string) string {
	p = strings.TrimPrefix(p, "$.")
	p = strings.ReplaceAll(p, "[", ".")
	p = strings.ReplaceAll(p, "]", "")
	return p
}

var hiddenInputRe = regexp.MustCompile(`(?i)<input[^>]*name=["']([^"']+)["'][^>]*value=["']([^"']{6,})["']`)
var metaCSRFRe = regexp.MustCompile(`(?i)<meta[^>]*name=["']([^"']*csrf[^"']*)["'][^>]*content=["']([^"']{6,})["']`)

// looksDynamic keeps plain words ("success", "application") out of
// correlation: a value must contain a digit, or be long.
func looksDynamic(v string) bool {
	if len(v) >= 20 {
		return true
	}
	for _, r := range v {
		if r >= '0' && r <= '9' {
			return len(v) >= 4
		}
	}
	return false
}

type corrSource struct {
	step    int
	where   string
	extract spec.Extract // Var is filled when applied
	hint    string       // preferred variable name
}

var nonName = regexp.MustCompile(`[^a-z0-9]+`)

func varName(hint string, used map[string]bool) string {
	n := strings.Trim(nonName.ReplaceAllString(strings.ToLower(hint), "_"), "_")
	if n == "" {
		n = "value"
	}
	base, i := n, 2
	for used[n] {
		n = base + "_" + strconv.Itoa(i)
		i++
	}
	used[n] = true
	return n
}

// correlate finds values a request sends that an earlier response produced.
// With apply it adds an Extract to the earlier step and swaps the value for
// {{var}} in the later one; without it only leaves notes.
func correlate(sc *Scenario, origs []Step, resp []respInfo, apply bool) {
	if len(resp) < 2 {
		return
	}
	known := map[string]corrSource{}
	usedVars := map[string]bool{}
	for _, v := range sc.Variables {
		usedVars[strings.ToLower(v.Name)] = true
	}
	count, applied := 0, 0
	extracted := map[string]string{} // value -> var name already extracted
	for j := 0; j < len(sc.Steps) && j < len(resp); j++ {
		og := origs[j]
		type cand struct {
			where, kind string
			idx         int
		}
		cands := map[string]cand{}
		if u, err := url.Parse(og.URL); err == nil {
			for _, seg := range strings.Split(u.Path, "/") {
				if d, err := url.PathUnescape(seg); err == nil && len(d) >= 4 {
					cands[d] = cand{"URL path", "url", 0}
				}
			}
			for k, vs := range u.Query() {
				for _, v := range vs {
					cands[v] = cand{"query parameter " + k, "url", 0}
				}
			}
		}
		for k, h := range og.Headers {
			v := h.Value
			if strings.HasPrefix(strings.ToLower(v), "bearer ") {
				v = v[7:]
			}
			cands[v] = cand{"header " + h.Name, "header", k}
		}
		for v, p := range jsonLeaves(og.Body) {
			cands[v] = cand{"request body " + p, "body", 0}
		}
		if og.Body != "" && !strings.HasPrefix(strings.TrimSpace(og.Body), "{") && !strings.HasPrefix(strings.TrimSpace(og.Body), "[") {
			if vals, err := url.ParseQuery(og.Body); err == nil {
				for k, vs := range vals {
					for _, v := range vs {
						cands[v] = cand{"form field " + k, "body", 0}
					}
				}
			}
		}
		for v, c := range cands {
			if len(v) < 6 || !looksDynamic(v) || strings.HasPrefix(v, "${") {
				continue
			}
			src, ok := known[v]
			if !ok || src.step >= j {
				continue
			}
			count++
			note := fmt.Sprintf("the %s equals %s in the response of step %d (%s)", c.where, src.where, src.step+1, sc.Steps[src.step].Name)
			if !apply {
				sc.Warnings = append(sc.Warnings, fmt.Sprintf("step %d %s: %s. Extract it there and reuse it here.", j+1, sc.Steps[j].Name, note))
				addNote(&sc.Steps[j], "correlation suggestion: "+note)
				continue
			}
			name, have := extracted[v]
			if !have {
				name = varName(src.hint, usedVars)
				ex := src.extract
				ex.Var = name
				sc.Steps[src.step].Extracts = append(sc.Steps[src.step].Extracts, ex)
				extracted[v] = name
			}
			ph := "${" + name + "}"
			st := &sc.Steps[j]
			switch c.kind {
			case "header":
				if c.idx < len(st.Headers) {
					old := og.Headers[c.idx].Value
					prefix := ""
					if strings.HasPrefix(strings.ToLower(old), "bearer ") {
						prefix = old[:7]
					}
					st.Headers[c.idx].Value = prefix + ph
				}
			case "url":
				for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
					st.URL = strings.ReplaceAll(st.URL, form, ph)
				}
			case "body":
				st.Body = strings.ReplaceAll(st.Body, v, ph)
				st.Body = strings.ReplaceAll(st.Body, url.QueryEscape(v), ph)
			}
			applied++
			sc.Warnings = append(sc.Warnings, fmt.Sprintf("step %d %s: correlated. %s; it is now {{%s}}, extracted in step %d.", j+1, st.Name, note, name, src.step+1))
		}
		r := resp[j]
		for v, p := range jsonLeaves(r.body) {
			if len(v) >= 6 && looksDynamic(v) {
				if _, ok := known[v]; !ok {
					known[v] = corrSource{step: j, where: "JSON field " + p, hint: lastKey(p),
						extract: spec.Extract{From: "body_json", Expr: engineJSONPath(p)}}
				}
			}
		}
		for _, m := range hiddenInputRe.FindAllStringSubmatch(r.body, 20) {
			if _, ok := known[m[2]]; !ok {
				known[m[2]] = corrSource{step: j, where: "HTML input " + m[1], hint: m[1],
					extract: spec.Extract{From: "body_regex", Expr: `(?i)<input[^>]*name=["']` + regexp.QuoteMeta(m[1]) + `["'][^>]*value=["']([^"']+)["']`}}
			}
		}
		for _, m := range metaCSRFRe.FindAllStringSubmatch(r.body, 5) {
			if _, ok := known[m[2]]; !ok {
				known[m[2]] = corrSource{step: j, where: "HTML meta " + m[1], hint: m[1],
					extract: spec.Extract{From: "body_regex", Expr: `(?i)<meta[^>]*name=["']` + regexp.QuoteMeta(m[1]) + `["'][^>]*content=["']([^"']+)["']`}}
			}
		}
	}
	if count > 0 && !apply {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("%d value(s) look like they come from an earlier response. Nothing was changed. Re-run the import with correlate on to apply them.", count))
	}
	if applied > 0 {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("%d value(s) were correlated automatically by exact match. Read each extract and check the replay returns what you expect.", applied))
	}
}

func lastKey(path string) string {
	p := strings.TrimSuffix(path, "]")
	if i := strings.LastIndexAny(p, ".["); i >= 0 {
		p = p[i+1:]
	}
	if p == "" || p == "$" {
		return "value"
	}
	return p
}

func addNote(st *Step, n string) {
	if st.Note == "" {
		st.Note = n
	} else {
		st.Note += " | " + n
	}
}
