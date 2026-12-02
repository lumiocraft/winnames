package check

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

func init() {
	impls["cors.reflect.credentials"] = corsReflect
	impls["cors.wildcard.credentials"] = corsWildcard
	impls["cors.null.origin"] = corsNull
	impls["cors.origin.match.loose"] = corsLoose
	impls["cors.preflight.open"] = corsPreflight
	impls["cors.vary.missing"] = corsVary
	impls["err.stacktrace"] = errStack
	impls["err.sql.text"] = errSQL
	impls["exp.files.well-known"] = expFiles
	impls["exp.dirlist"] = expDirlist
	impls["exp.trace.enabled"] = expTrace
	impls["exp.methods.options"] = expOptions
	impls["redir.open"] = redirOpen
}

const probeOrigin = "https://classload-check.invalid"

func (r *run) corsURL() string {
	p := r.opts.Inputs.APIPath
	if p == "" {
		p = "/"
	}
	return r.abs(p).String()
}

func (r *run) corsProbe(ctx context.Context, key, origin string) *resp {
	ck := "cors:" + key
	if c, ok := r.cache[ck]; ok {
		return c
	}
	x := r.try(ctx, req{Method: "GET", URL: r.corsURL(), Header: map[string]string{"Origin": origin}})
	if x != nil {
		r.cache[ck] = x
	}
	return x
}

func acao(x *resp) (string, bool) {
	return x.Header.Get("Access-Control-Allow-Origin"), strings.EqualFold(x.Header.Get("Access-Control-Allow-Credentials"), "true")
}

func corsLine(x *resp) string {
	return hdrLine(x.Header, "Access-Control-Allow-Origin") + "; " + hdrLine(x.Header, "Access-Control-Allow-Credentials")
}

func corsReflect(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.corsProbe(ctx, "a", probeOrigin)
	if x == nil || x.Err != nil {
		return nil, "no response"
	}
	if o, cr := acao(x); o == probeOrigin && cr {
		return find(d, Certain, x.URL, "Origin: "+probeOrigin+" -> "+corsLine(x)), ""
	}
	return nil, ""
}

func corsWildcard(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.corsProbe(ctx, "a", probeOrigin)
	if x == nil || x.Err != nil {
		return nil, "no response"
	}
	o, cr := acao(x)
	sets := x.Header.Get("Set-Cookie") != "" || cr
	if o == "*" && sets {
		return find(d, Certain, x.URL, corsLine(x)+"; "+hdrLine(x.Header, "Set-Cookie")[:11]+" present"), ""
	}
	return nil, ""
}

func corsNull(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.corsProbe(ctx, "null", "null")
	if x == nil || x.Err != nil {
		return nil, "no response"
	}
	if o, _ := acao(x); o == "null" {
		return find(d, Certain, x.URL, "Origin: null -> "+corsLine(x)), ""
	}
	return nil, ""
}

func corsLoose(ctx context.Context, r *run, d Def) (*Finding, string) {
	host := r.base.Hostname()
	var hits []string
	for i, o := range []string{"https://" + host + ".classload-check.invalid", "https://classload-check-" + host + ".invalid"} {
		x := r.corsProbe(ctx, fmt.Sprint("loose", i), o)
		if x == nil {
			return nil, "request not sent"
		}
		if got, _ := acao(x); got == o {
			hits = append(hits, "Origin: "+o+" -> "+hdrLine(x.Header, "Access-Control-Allow-Origin"))
		}
	}
	if len(hits) > 0 {
		return find(d, Certain, r.corsURL(), strings.Join(hits, "; ")), ""
	}
	return nil, ""
}

func corsPreflight(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.try(ctx, req{Method: "OPTIONS", URL: r.corsURL(), Header: map[string]string{"Origin": probeOrigin,
		"Access-Control-Request-Method": "DELETE", "Access-Control-Request-Headers": "authorization"}})
	if x == nil {
		return nil, "request not sent"
	}
	if x.Err != nil {
		return nil, ""
	}
	o := x.Header.Get("Access-Control-Allow-Origin")
	m := strings.ToUpper(x.Header.Get("Access-Control-Allow-Methods"))
	if (o == probeOrigin || o == "*") && (strings.Contains(m, "DELETE") || strings.Contains(m, "PUT") || strings.TrimSpace(m) == "*") {
		return find(d, Likely, x.URL, hdrLine(x.Header, "Access-Control-Allow-Origin")+"; "+hdrLine(x.Header, "Access-Control-Allow-Methods")), ""
	}
	return nil, ""
}

func corsVary(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.corsProbe(ctx, "a", probeOrigin)
	if x == nil || x.Err != nil {
		return nil, "no response"
	}
	o, _ := acao(x)
	if o == probeOrigin && !strings.Contains(strings.ToLower(strings.Join(x.Header.Values("Vary"), ",")), "origin") {
		return find(d, Certain, x.URL, corsLine(x)+"; "+hdrLine(x.Header, "Vary")), ""
	}
	return nil, ""
}

// ---- error leakage: three benign requests, bodies scanned for known signatures ----

var stackSigs = regexp.MustCompile(`(?i)(Traceback \(most recent call last\)|goroutine \d+ \[|\bpanic: |Stack trace:|\n\s+at [\w$.]+\([\w$.]+\.(java|kt|scala):\d+\)|Exception in thread|System\.\w+Exception|node_modules/|/usr/(local/)?lib/python|\bon line \d+|Whoops, looks like something went wrong|at \w+\.<anonymous>|\.php:\d+)`)
var sqlSigs = regexp.MustCompile(`(?i)(You have an error in your SQL syntax|SQLSTATE\[|\bORA-\d{5}|pg_query\(\)|psycopg2\.|SQLite3::|sqlite3\.OperationalError|Unclosed quotation mark|mysqli?_(query|fetch)|syntax error at or near)`)

func (r *run) errorProbes(ctx context.Context) []*resp {
	if v, ok := r.cache["errprobes"]; ok {
		return []*resp{v}
	}
	var out []*resp
	for _, p := range []string{"/classload-check-not-found-3f9a", "/" + strings.Repeat("a", 1000), "/?classload_check=" + strings.Repeat("9", 600)} {
		x := r.try(ctx, req{Method: "GET", URL: r.abs(p).String()})
		if x != nil && x.Err == nil {
			out = append(out, x)
		}
	}
	r.errResp = out
	r.cache["errprobes"] = &resp{}
	return out
}

func errProbeBodies(ctx context.Context, r *run) []*resp {
	if r.errResp == nil {
		r.errorProbes(ctx)
	}
	return r.errResp
}

func errStack(ctx context.Context, r *run, d Def) (*Finding, string) {
	for _, x := range errProbeBodies(ctx, r) {
		if m := stackSigs.Find(x.Body); m != nil {
			return find(d, Certain, x.URL, fmt.Sprintf("HTTP %d body contains %q", x.Status, short(string(m), 80))), ""
		}
	}
	return nil, ""
}

func errSQL(ctx context.Context, r *run, d Def) (*Finding, string) {
	for _, x := range errProbeBodies(ctx, r) {
		if m := sqlSigs.Find(x.Body); m != nil {
			return find(d, Certain, x.URL, fmt.Sprintf("HTTP %d body contains %q", x.Status, short(string(m), 80))), ""
		}
	}
	pgs, _ := r.pages(ctx)
	for _, p := range pgs {
		if m := sqlSigs.Find(p.R.Body); m != nil {
			return find(d, Certain, p.URL, fmt.Sprintf("body contains %q", short(string(m), 80))), ""
		}
	}
	return nil, ""
}

// ---- exposure ----

type fileSig struct {
	Path string
	Sig  func(b []byte) bool
}

func has(sub string) func([]byte) bool {
	return func(b []byte) bool { return bytes.Contains(b, []byte(sub)) }
}
func rx(p string) func([]byte) bool {
	re := regexp.MustCompile(p)
	return func(b []byte) bool { return re.Match(b) }
}

// wellKnown is a fixed list. Each entry needs a content signature so a catch-all 200 page is not reported.
var wellKnown = []fileSig{
	{"/.git/HEAD", rx(`^ref: refs/`)},
	{"/.git/config", has("[core]")},
	{"/.env", rx(`(?m)^[A-Z][A-Z0-9_]{2,}=`)},
	{"/.svn/entries", rx(`^\d+\s*\n`)},
	{"/.DS_Store", has("Bud1")},
	{"/.htpasswd", rx(`(?m)^[^:\s]+:(\$apr1\$|\{SHA\}|\$2[aby]\$)`)},
	{"/.aws/credentials", has("aws_access_key_id")},
	{"/id_rsa", rx(`BEGIN [A-Z ]*PRIVATE KEY`)},
	{"/server-status", has("Apache Server Status")},
	{"/phpinfo.php", has("phpinfo()")},
	{"/actuator/env", has("propertySources")},
	{"/debug/pprof/", has("Types of profiles available")},
	{"/backup.sql", rx(`(?i)(CREATE TABLE|INSERT INTO)`)},
	{"/dump.sql", rx(`(?i)(CREATE TABLE|INSERT INTO)`)},
	{"/database.sql", rx(`(?i)(CREATE TABLE|INSERT INTO)`)},
	{"/backup.zip", rx(`^PK\x03\x04`)},
	{"/wp-config.php.bak", has("DB_PASSWORD")},
	{"/config.php.bak", has("<?php")},
	{"/config.json", rx(`(?i)"(password|secret|api_?key|token)"\s*:`)},
	{"/web.config", has("<configuration")},
}

func expFiles(ctx context.Context, r *run, d Def) (*Finding, string) {
	var hits []string
	var first string
	for _, f := range wellKnown {
		x := r.try(ctx, req{Method: "GET", URL: r.abs(f.Path).String()})
		if x == nil {
			if r.lastErr != nil {
				break
			}
			continue
		}
		if x.Err == nil && x.Status == 200 && f.Sig(x.Body) {
			hits = append(hits, f.Path)
			if first == "" {
				first = x.URL
			}
		}
	}
	if len(hits) > 0 {
		// The evidence is the path list only; file content is never copied into the report.
		return find(d, Certain, first, "reachable with matching content: "+strings.Join(hits, ", ")), ""
	}
	return nil, ""
}

var dirSig = regexp.MustCompile(`(?i)(<title>Index of /|Directory listing for /|<h1>Index of /)`)

func expDirlist(ctx context.Context, r *run, d Def) (*Finding, string) {
	pgs, _ := r.pages(ctx)
	for _, p := range pgs {
		if dirSig.Match(p.R.Body) {
			return find(d, Certain, p.URL, "page looks like an automatic directory index"), ""
		}
	}
	for _, x := range errProbeBodies(ctx, r) {
		if dirSig.Match(x.Body) {
			return find(d, Certain, x.URL, "page looks like an automatic directory index"), ""
		}
	}
	return nil, ""
}

func expTrace(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.try(ctx, req{Method: "TRACE", URL: r.abs("/").String(), Header: map[string]string{"X-Classload-Trace": "probe"}})
	if x == nil {
		return nil, "request not sent"
	}
	if x.Err == nil && x.Status == 200 && (strings.Contains(strings.ToLower(x.Header.Get("Content-Type")), "message/http") || bytes.Contains(x.Body, []byte("X-Classload-Trace"))) {
		return find(d, Certain, x.URL, fmt.Sprintf("TRACE returned HTTP 200 and echoed the request headers")), ""
	}
	return nil, ""
}

func expOptions(ctx context.Context, r *run, d Def) (*Finding, string) {
	x := r.try(ctx, req{Method: "OPTIONS", URL: r.abs("/").String()})
	if x == nil {
		return nil, "request not sent"
	}
	if x.Err != nil {
		return nil, ""
	}
	allow := strings.ToUpper(x.Header.Get("Allow"))
	var risky []string
	for _, m := range []string{"PUT", "DELETE", "TRACE", "CONNECT", "PATCH"} {
		if strings.Contains(allow, m) {
			risky = append(risky, m)
		}
	}
	if len(risky) > 0 {
		return find(d, Certain, x.URL, "Allow: "+allow+" (risky: "+strings.Join(risky, ", ")+")"), ""
	}
	return nil, ""
}

// ---- open redirect ----

func redirOpen(ctx context.Context, r *run, d Def) (*Finding, string) {
	key := r.opts.Inputs.RedirectKey
	if key == "" {
		key = "next"
	}
	eps := r.opts.Inputs.RedirectURLs
	if len(eps) > 2 {
		eps = eps[:2] // the catalogue bound is 6 requests: 3 variants for each of 2 endpoints
	}
	for _, ep := range eps {
		u := r.abs(ep)
		if u == nil {
			continue
		}
		for _, v := range []string{"https://classload-check.invalid", "//classload-check.invalid", `/\classload-check.invalid`} {
			q := *u
			vals := q.Query()
			vals.Set(key, v)
			q.RawQuery = vals.Encode()
			x := r.try(ctx, req{Method: "GET", URL: q.String()})
			if x == nil {
				if r.lastErr != nil {
					return nil, ""
				}
				continue
			}
			if x.Err == nil && x.Status >= 300 && x.Status < 400 {
				loc := x.Header.Get("Location")
				// Parse like a browser: backslash acts as a slash.
				l, err := url.Parse(strings.ReplaceAll(loc, `\`, "/"))
				if err == nil && strings.EqualFold(l.Hostname(), "classload-check.invalid") {
					return find(d, Certain, q.String(), fmt.Sprintf("HTTP %d; %s", x.Status, hdrLine(x.Header, "Location"))), ""
				}
			}
		}
	}
	return nil, ""
}

var _ = http.StatusOK
