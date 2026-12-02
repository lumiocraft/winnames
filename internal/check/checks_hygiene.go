package check

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Passive hygiene checks: they read ordinary responses (robots.txt is the
// only extra fetch, plus the sitemaps it names, capped and same-host only).

func init() {
	impls["hdr.ratelimit.missing"] = ratelimitMissing
	impls["exp.robots.sanity"] = robotsSanity
}

// ratelimitMissing only reads the pages already fetched: if no response
// advertises throttling, the site owner cannot see whether one exists.
func ratelimitMissing(ctx context.Context, r *run, d Def) (*Finding, string) {
	pgs, _ := r.pages(ctx)
	seen := 0
	for _, p := range pgs {
		if p.R == nil || p.R.Err != nil {
			continue
		}
		seen++
		for k := range p.R.Header {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "ratelimit") || strings.HasPrefix(lk, "x-ratelimit") || lk == "retry-after" {
				return nil, ""
			}
		}
	}
	if seen == 0 {
		return nil, "no response to check"
	}
	return find(d, Hint, r.base.String(),
		fmt.Sprintf("%d responses checked; none carried RateLimit, X-RateLimit-* or Retry-After, so no throttling is advertised", seen)), ""
}

// sensitivePath matches Disallow entries that name things better not named:
// a Disallow line is public knowledge, not protection.
var sensitivePath = regexp.MustCompile(`(?i)^/(admin|internal|backup|backups|private|debug|staging|old|test|tmp|conf|secret)`)

// robotsSanity fetches /robots.txt, follows up to three same-host Sitemap
// references and checks they answer with XML, and flags Disallow lines that
// disclose sensitive-looking paths.
func robotsSanity(ctx context.Context, r *run, d Def) (*Finding, string) {
	u := r.abs("/robots.txt")
	x := r.try(ctx, req{Method: "GET", URL: u.String()})
	if x == nil {
		return nil, "" // budget error is remembered by try
	}
	if x.Err != nil || x.Status != 200 {
		return nil, "" // no usable robots.txt: nothing to check
	}
	var sitemaps, sensitive []string
	for _, line := range strings.Split(string(x.Body), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Sitemap:"); ok {
			sitemaps = append(sitemaps, strings.TrimSpace(v))
		}
		if v, ok := strings.CutPrefix(line, "Disallow:"); ok {
			if p := strings.TrimSpace(v); sensitivePath.MatchString(p) {
				sensitive = append(sensitive, p)
			}
		}
	}
	var broken []string
	checked := 0
	for _, sm := range sitemaps {
		if checked >= 3 {
			break
		}
		su, err := url.Parse(sm)
		if err != nil || su.Host == "" {
			checked++
			broken = append(broken, sm+" (bad URL)")
			continue
		}
		if !r.hostAllowed(su.Host) {
			continue // never fetch another host, even one robots.txt names
		}
		checked++
		y := r.try(ctx, req{Method: "GET", URL: su.String()})
		if y == nil {
			break
		}
		if y.Err != nil || y.Status != 200 {
			broken = append(broken, fmt.Sprintf("%s (status %d)", su, y.Status))
			continue
		}
		ct := strings.ToLower(y.Header.Get("Content-Type"))
		body := string(y.Body)
		if !strings.Contains(ct, "xml") && !strings.Contains(body, "<?xml") && !strings.Contains(body, "<urlset") && !strings.Contains(body, "<sitemapindex") {
			broken = append(broken, sm+" (not XML)")
		}
	}
	if len(sensitive) > 0 {
		shown := sensitive
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return find(d, Hint, u.String(),
			fmt.Sprintf("robots.txt names %d sensitive-looking paths (%s); a Disallow line is public knowledge, not protection", len(sensitive), strings.Join(shown, ", "))), ""
	}
	if len(broken) > 0 {
		return find(d, Hint, u.String(), "robots.txt points at sitemaps that do not answer: "+strings.Join(broken, ", ")), ""
	}
	return nil, ""
}
