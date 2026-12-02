package check

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

func init() {
	impls["auth.ratelimit.none"] = authRate
	impls["auth.lockout.none"] = authLockout
	impls["auth.enum.response"] = authEnum
	impls["res.headerlimit"] = resHeaders
	impls["res.bodylimit"] = resBody
}

const wrongPassword = "classload-check-wrong-password"

func authRate(ctx context.Context, r *run, d Def) (*Finding, string) {
	const n = 30
	u := r.abs(r.opts.Inputs.APIPath).String()
	for i := 0; i < n; i++ {
		x := r.try(ctx, req{Method: "GET", URL: u})
		if x == nil {
			return nil, "budget used up"
		}
		if x.Err != nil {
			return nil, "endpoint stopped answering"
		}
		if i == 0 && x.Status == 404 {
			return nil, "endpoint answers 404: wrong --api-path?" // probing a missing endpoint says nothing about throttling
		}
		if x.Status == 429 || x.Header.Get("Retry-After") != "" || x.Header.Get("X-RateLimit-Limit") != "" || x.Header.Get("RateLimit-Limit") != "" ||
			x.Header.Get("RateLimit") != "" || x.Header.Get("X-RateLimit-Remaining") != "" {
			return nil, ""
		}
	}
	return find(d, Likely, u, fmt.Sprintf("%d requests in a row: no 429, no Retry-After, no RateLimit headers", n)), ""
}

func (r *run) login(ctx context.Context, user, pass string) *resp {
	v := url.Values{}
	for k, tpl := range r.opts.Inputs.LoginForm {
		tpl = strings.ReplaceAll(tpl, "{user}", user)
		tpl = strings.ReplaceAll(tpl, "{password}", pass)
		v.Set(k, tpl)
	}
	return r.try(ctx, req{Method: "POST", URL: r.abs(r.opts.Inputs.LoginURL).String(),
		Header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, Body: []byte(v.Encode())})
}

var lockWords = []string{"locked", "too many", "try again later", "temporarily", "captcha", "rate limit", "blocked"}

func lockSignal(x *resp) bool {
	if x.Status == 429 || x.Status == 423 || x.Header.Get("Retry-After") != "" {
		return true
	}
	b := strings.ToLower(string(x.Body))
	for _, w := range lockWords {
		if strings.Contains(b, w) {
			return true
		}
	}
	return false
}

func authLockout(ctx context.Context, r *run, d Def) (*Finding, string) {
	const n = 12
	var first *resp
	start := time.Now()
	for i := 0; i < n; i++ {
		x := r.login(ctx, r.opts.Inputs.TestUser, wrongPassword)
		if x == nil {
			return nil, "budget used up"
		}
		if x.Err != nil {
			return nil, "login endpoint stopped answering"
		}
		if lockSignal(x) {
			return nil, ""
		}
		if first == nil {
			if x.Status == 404 || x.Status == 405 {
				return nil, fmt.Sprintf("login URL answers %d: wrong --login-url?", x.Status) // no login here to lock out
			}
			first = x
		} else if x.Status != first.Status {
			return nil, "" // behaviour changed: some control is active
		}
	}
	if time.Since(start) > 15*time.Second {
		return nil, "" // responses got slow: a delay is a throttle
	}
	return find(d, Likely, first.URL, fmt.Sprintf("%d wrong-password attempts for the test user: HTTP %d every time, no lock or delay seen", n, first.Status)), ""
}

func authEnum(ctx context.Context, r *run, d Def) (*Finding, string) {
	var known, unknown []*resp
	for i := 0; i < 2; i++ {
		a := r.login(ctx, r.opts.Inputs.TestUser, wrongPassword)
		b := r.login(ctx, "classload-check-no-such-user", wrongPassword)
		if a == nil || b == nil {
			return nil, "budget used up"
		}
		if a.Err != nil || b.Err != nil {
			return nil, "login endpoint stopped answering"
		}
		known, unknown = append(known, a), append(unknown, b)
	}
	if known[0].Status == 404 || known[0].Status == 405 {
		return nil, fmt.Sprintf("login URL answers %d: wrong --login-url?", known[0].Status)
	}
	if lockSignal(known[1]) || lockSignal(unknown[1]) {
		return nil, "login endpoint throttled the probes"
	}
	a, b := known[0], unknown[0]
	if a.Status != b.Status || string(a.Body) != string(b.Body) {
		return find(d, Likely, a.URL, fmt.Sprintf("known user: HTTP %d, %d bytes; unknown user: HTTP %d, %d bytes", a.Status, len(a.Body), b.Status, len(b.Body))), ""
	}
	return nil, ""
}

// ---- size limits ----

func resHeaders(ctx context.Context, r *run, d Def) (*Finding, string) {
	probes := []req{
		{Pad: 8 << 10}, {Pad: 16 << 10}, {Pad: 64 << 10}, {Extra: 100},
	}
	var bad []string
	for _, q := range probes {
		q.Method, q.URL = "GET", r.abs("/").String()
		x := r.try(ctx, q)
		if x == nil {
			return nil, "budget used up"
		}
		label := fmt.Sprintf("%d KiB header", q.Pad>>10)
		if q.Extra > 0 {
			label = fmt.Sprintf("%d extra headers", q.Extra)
		}
		switch {
		case x.Err != nil && strings.Contains(strings.ToLower(x.Err.Error()), "timeout"):
			bad = append(bad, label+": no answer (hang)")
		case x.Err == nil && x.Status >= 500:
			bad = append(bad, fmt.Sprintf("%s: HTTP %d", label, x.Status))
		}
	}
	if len(bad) > 0 {
		return find(d, Certain, r.abs("/").String(), strings.Join(bad, "; ")), ""
	}
	return nil, ""
}

func resBody(ctx context.Context, r *run, d Def) (*Finding, string) {
	u := r.abs(r.opts.Inputs.APIPath).String()
	for _, size := range []int{256 << 10, 2 << 20, 8 << 20} {
		body := []byte(`{"classload_check":"` + strings.Repeat("a", size) + `"}`)
		x := r.try(ctx, req{Method: "POST", URL: u, Header: map[string]string{"Content-Type": "application/json"}, Body: body})
		if x == nil {
			return nil, "budget used up"
		}
		if x.Err != nil {
			return nil, "" // the server cut the connection: a limit exists
		}
		if size == 8<<20 {
			switch {
			case x.Status >= 500:
				return find(d, Likely, u, fmt.Sprintf("8 MiB body: HTTP %d (server error instead of 413)", x.Status)), ""
			case x.Status >= 200 && x.Status < 300:
				return find(d, Hint, u, fmt.Sprintf("8 MiB body accepted with HTTP %d", x.Status)), ""
			}
		}
		if x.Status == 413 || x.Status == 400 {
			return nil, ""
		}
	}
	return nil, ""
}
