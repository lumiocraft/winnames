package check

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var impls = map[string]checkFn{}

func init() {
	impls["hdr.hsts.missing"] = hstsMissing
	impls["hdr.hsts.weak"] = hstsWeak
	impls["hdr.csp.missing"] = htmlHeader("Content-Security-Policy", "no HTML response to check", nil)
	impls["hdr.csp.unsafe"] = cspUnsafe
	impls["hdr.nosniff.missing"] = nosniff
	impls["hdr.framing.missing"] = framing
	impls["hdr.referrer.missing"] = htmlHeader("Referrer-Policy", "no HTML response to check", nil)
	impls["hdr.permissions.missing"] = htmlHeader("Permissions-Policy", "no HTML response to check", nil)
	impls["hdr.banner.version"] = banner
	impls["hdr.cache.sensitive"] = cacheSensitive
	impls["cookie.secure.missing"] = cookieCheck(func(c *http.Cookie, sess bool) string {
		if !c.Secure {
			return c.Name + " has no Secure flag"
		}
		return ""
	})
	impls["cookie.httponly.missing"] = cookieCheck(func(c *http.Cookie, sess bool) string {
		if sess && !c.HttpOnly {
			return c.Name + " (session-like) has no HttpOnly flag"
		}
		return ""
	})
	impls["cookie.samesite.missing"] = cookieCheck(func(c *http.Cookie, sess bool) string {
		if c.SameSite == http.SameSiteDefaultMode {
			return ""
		}
		if c.SameSite == 0 {
			return c.Name + " has no SameSite attribute"
		}
		return ""
	})
	impls["cookie.prefix.unused"] = cookieCheck(func(c *http.Cookie, sess bool) string {
		if sess && !strings.HasPrefix(c.Name, "__Host-") && !strings.HasPrefix(c.Name, "__Secure-") {
			return c.Name + " (session-like) does not use a __Host- or __Secure- prefix"
		}
		return ""
	})
	impls["cookie.domain.broad"] = cookieCheck(func(c *http.Cookie, sess bool) string {
		if sess && c.Domain != "" {
			return c.Name + " (session-like) sets Domain=" + c.Domain + ", so every subdomain receives it"
		}
		return ""
	})
}

func firstPage(ctx context.Context, r *run) (*page, string) {
	pgs, _ := r.pages(ctx)
	if len(pgs) == 0 || pgs[0].R.Err != nil {
		return nil, "no response from the target"
	}
	return pgs[0], ""
}

func hstsMissing(ctx context.Context, r *run, d Def) (*Finding, string) {
	p, why := firstPage(ctx, r)
	if p == nil {
		return nil, why
	}
	if p.R.Header.Get("Strict-Transport-Security") == "" {
		return find(d, Certain, p.URL, hdrLine(p.R.Header, "Strict-Transport-Security")), ""
	}
	return nil, ""
}

var maxAge = regexp.MustCompile(`(?i)max-age\s*=\s*"?(\d+)`)

func hstsWeak(ctx context.Context, r *run, d Def) (*Finding, string) {
	p, why := firstPage(ctx, r)
	if p == nil {
		return nil, why
	}
	v := p.R.Header.Get("Strict-Transport-Security")
	if v == "" {
		return nil, "no HSTS header (see hdr.hsts.missing)"
	}
	m := maxAge.FindStringSubmatch(v)
	if m == nil {
		return find(d, Certain, p.URL, "Strict-Transport-Security: "+v+" (no max-age)"), ""
	}
	if n, _ := strconv.ParseInt(m[1], 10, 64); n < 15552000 {
		return find(d, Certain, p.URL, "Strict-Transport-Security: "+v), ""
	}
	return nil, ""
}

// htmlHeader flags HTML pages that lack a header.
func htmlHeader(name, skip string, _ func(string) bool) checkFn {
	return func(ctx context.Context, r *run, d Def) (*Finding, string) {
		pgs, _ := r.pages(ctx)
		h := htmlPages(pgs)
		if len(h) == 0 {
			return nil, skip
		}
		for _, p := range h {
			if p.R.Header.Get(name) == "" {
				return find(d, Certain, p.URL, hdrLine(p.R.Header, name)), ""
			}
		}
		return nil, ""
	}
}

func cspUnsafe(ctx context.Context, r *run, d Def) (*Finding, string) {
	pgs, _ := r.pages(ctx)
	seen := false
	for _, p := range pgs {
		v := p.R.Header.Get("Content-Security-Policy")
		if v == "" {
			continue
		}
		seen = true
		for _, dir := range strings.Split(v, ";") {
			f := strings.Fields(strings.TrimSpace(dir))
			if len(f) == 0 || (f[0] != "script-src" && f[0] != "default-src" && f[0] != "script-src-elem") {
				continue
			}
			for _, src := range f[1:] {
				s := strings.ToLower(src)
				if s == "'unsafe-inline'" || s == "'unsafe-eval'" || s == "*" || s == "data:" || s == "http:" || s == "https:" {
					return find(d, Certain, p.URL, "Content-Security-Policy: "+short(v, 300)+" (weak source "+src+" in "+f[0]+")"), ""
				}
			}
		}
	}
	if !seen {
		return nil, "no Content-Security-Policy header (see hdr.csp.missing)"
	}
	return nil, ""
}

func nosniff(ctx context.Context, r *run, d Def) (*Finding, string) {
	p, why := firstPage(ctx, r)
	if p == nil {
		return nil, why
	}
	if !strings.EqualFold(strings.TrimSpace(p.R.Header.Get("X-Content-Type-Options")), "nosniff") {
		return find(d, Certain, p.URL, hdrLine(p.R.Header, "X-Content-Type-Options")), ""
	}
	return nil, ""
}

func framing(ctx context.Context, r *run, d Def) (*Finding, string) {
	pgs, _ := r.pages(ctx)
	h := htmlPages(pgs)
	if len(h) == 0 {
		return nil, "no HTML response to check"
	}
	for _, p := range h {
		csp := strings.ToLower(p.R.Header.Get("Content-Security-Policy"))
		if p.R.Header.Get("X-Frame-Options") == "" && !strings.Contains(csp, "frame-ancestors") {
			return find(d, Certain, p.URL, hdrLine(p.R.Header, "X-Frame-Options")+"; no CSP frame-ancestors"), ""
		}
	}
	return nil, ""
}

var versioned = regexp.MustCompile(`[A-Za-z][A-Za-z0-9._-]*/\d+(\.\d+)+|(?i:php|asp\.net|express|tomcat|jetty|apache|nginx)\D{0,3}\d+\.\d+`)

func banner(ctx context.Context, r *run, d Def) (*Finding, string) {
	p, why := firstPage(ctx, r)
	if p == nil {
		return nil, why
	}
	var hits []string
	for _, n := range []string{"Server", "X-Powered-By", "X-AspNet-Version", "X-AspNetMvc-Version", "X-Generator"} {
		for _, v := range p.R.Header.Values(n) {
			if versioned.MatchString(v) {
				hits = append(hits, n+": "+v)
			}
		}
	}
	if len(hits) > 0 {
		return find(d, Certain, p.URL, strings.Join(hits, "; ")), ""
	}
	return nil, ""
}

func cacheSensitive(ctx context.Context, r *run, d Def) (*Finding, string) {
	pgs, _ := r.pages(ctx)
	var bad []string
	for _, p := range pgs {
		if p.R.Err != nil || p.R.Status < 200 || p.R.Status >= 300 {
			continue
		}
		cc := strings.ToLower(p.R.Header.Get("Cache-Control"))
		if !strings.Contains(cc, "no-store") && !strings.Contains(cc, "private") && !strings.Contains(cc, "no-cache") {
			bad = append(bad, fmt.Sprintf("%s -> %s", p.Path, hdrLine(p.R.Header, "Cache-Control")))
		}
	}
	if len(bad) > 0 {
		return find(d, Likely, pgs[0].URL, strings.Join(bad, "; ")), ""
	}
	return nil, ""
}

var sessionName = regexp.MustCompile(`(?i)(sess|sid|token|auth|jwt|login|csrf|xsrf|remember)`)

// cookieCheck evaluates every Set-Cookie seen on the fetched pages. Values are never put in evidence.
func cookieCheck(bad func(c *http.Cookie, session bool) string) checkFn {
	return func(ctx context.Context, r *run, d Def) (*Finding, string) {
		pgs, _ := r.pages(ctx)
		var hits []string
		n := 0
		var url string
		for _, p := range pgs {
			if p.R.Err != nil {
				continue
			}
			res := http.Response{Header: p.R.Header}
			for _, c := range res.Cookies() {
				n++
				if m := bad(c, sessionName.MatchString(c.Name)); m != "" {
					hits = append(hits, m)
					if url == "" {
						url = p.URL
					}
				}
			}
		}
		if n == 0 {
			return nil, "no cookie set by the checked pages"
		}
		if len(hits) > 0 {
			return find(d, Certain, url, strings.Join(hits, "; ")), ""
		}
		return nil, ""
	}
}
