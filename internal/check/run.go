package check

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
)

// Errors returned by Run and Plan.
var (
	ErrRefused     = errors.New("refused by safety")
	ErrBudget      = errors.New("check budget used up")
	ErrUnreachable = errors.New("target not reachable")
)

// Engine is the one Runner implementation: L0 and L1 checks. L2 is not built.
type Engine struct{}

// Defaults.
const (
	DefaultSlack       = 6 // shared page fetches and the shared TLS handshake
	DefaultMaxBytes    = 16 << 20
	DefaultMaxDuration = 2 * time.Minute
	DefaultBodyRead    = 64 << 10
	maxReqHardLimit    = 500
)

// run holds the state of one run. Every network action goes through send or
// handshake, the single place where the gate, the budget and the byte
// accounting are enforced.
type run struct {
	opts   Options
	base   *url.URL
	host   string // canonical host name
	client *http.Client
	dialer *net.Dialer
	tlsCfg func() *tls.Config

	mu       sync.Mutex
	requests int
	bytes    int64
	maxReq   int
	maxBytes int64
	bodyRead int

	lastErr    error
	pinMu      sync.Mutex
	pins       map[string]string // host -> the one IP this run dials
	errResp    []*resp
	pageCache  []*page
	pagesDone  bool
	cache      map[string]*resp
	handshakes map[string]*hsResult
}

// Resp is what a check sees of a response. The body is capped.
type resp struct {
	Status int
	Header http.Header
	Body   []byte
	Proto  string
	URL    string
	Err    error // transport error (reset, timeout); Status is 0 then
}

type page struct {
	Path string
	URL  string
	R    *resp
}

func (e Engine) normalise(o Options) (Options, *url.URL, error) {
	if o.Test == nil {
		return o, nil, errors.New("check: no target")
	}
	if err := o.Decision.Err(); err != nil {
		return o, nil, fmt.Errorf("%w: %v", ErrRefused, err)
	}
	if o.Decision.Host == "" {
		return o, nil, fmt.Errorf("%w: no safety decision for the target", ErrRefused)
	}
	u, err := url.Parse(o.Test.Target.BaseURL)
	if err != nil || u.Host == "" {
		return o, nil, errors.New("check: bad target URL")
	}
	if !safety.AllowedRequestHost(o.Decision, u.Host, o.Safety, o.Test) {
		return o, nil, fmt.Errorf("%w: host %s not allowed", ErrRefused, u.Host)
	}
	if o.MaxLevel > L1 {
		h, _ := safety.CanonHost(u.Hostname())
		if o.ResilienceConfirm != h {
			return o, nil, fmt.Errorf("%w: L2 resilience checks hold slow connections and open many connections to the target; type the target host name again in --resilience-confirm (want %q)", ErrRefused, h)
		}
	}
	if o.Resilient.SlowConns <= 0 {
		o.Resilient.SlowConns = 30
	}
	if o.Resilient.SlowConns > 100 {
		o.Resilient.SlowConns = 100
	}
	if o.Resilient.SlowHold <= 0 {
		o.Resilient.SlowHold = 20 * time.Second
	}
	if o.Resilient.SlowHold > 60*time.Second {
		o.Resilient.SlowHold = 60 * time.Second
	}
	if o.Budget.MaxBytesSent <= 0 {
		o.Budget.MaxBytesSent = DefaultMaxBytes
	}
	if o.Budget.MaxDuration <= 0 {
		o.Budget.MaxDuration = DefaultMaxDuration
	}
	if o.Budget.MaxDuration > 10*time.Minute {
		o.Budget.MaxDuration = 10 * time.Minute
	}
	if o.Budget.MaxBytesPerReq <= 0 {
		o.Budget.MaxBytesPerReq = DefaultBodyRead
	}
	if len(o.Inputs.Paths) == 0 {
		o.Inputs.Paths = nil
	}
	if len(o.Inputs.Paths) > 5 {
		o.Inputs.Paths = o.Inputs.Paths[:5]
	}
	// Input paths land in raw request lines (res.slowbody) and URLs: no
	// control characters, or a pasted config could smuggle extra requests.
	for _, s := range append(append([]string{o.Inputs.APIPath, o.Inputs.LoginURL}, o.Inputs.Paths...), o.Inputs.RedirectURLs...) {
		if strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return o, nil, fmt.Errorf("%w: input paths must not contain control characters", ErrRefused)
		}
	}
	if o.FailOn == "" {
		o.FailOn = High
	}
	return o, u, nil
}

// selection returns the checks that will run and the ones skipped before any traffic.
// budgetFor is the request budget: the user's value, or the sum of the bounds
// of the selected checks plus DefaultSlack. Never above the hard ceiling.
func budgetFor(o Options, defs []Def) int {
	n := o.Budget.MaxRequests
	if n <= 0 {
		n = DefaultSlack
		for _, d := range defs {
			n += d.Requests
		}
	}
	return min(n, maxReqHardLimit)
}

func selection(o Options, u *url.URL) (run []Def, skipped []Skipped) {
	for _, d := range Catalog {
		if len(o.Only) > 0 && !matchAny(d, o.Only) {
			continue
		}
		if matchAny(d, o.Skip) {
			skipped = append(skipped, Skipped{d.ID, "skipped by --skip"})
			continue
		}
		if d.Level > o.MaxLevel {
			skipped = append(skipped, Skipped{d.ID, "needs level " + d.Level.String()})
			continue
		}
		if why := notApplicable(d, o, u); why != "" {
			skipped = append(skipped, Skipped{d.ID, why})
			continue
		}
		run = append(run, d)
	}
	return
}

func matchAny(d Def, list []string) bool {
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if s == d.ID || s == string(d.Category) || strings.HasPrefix(d.ID, s+".") {
			return true
		}
	}
	return false
}

// notApplicable gives the reason a check cannot run with these inputs, or "".
func notApplicable(d Def, o Options, u *url.URL) string {
	in := o.Inputs
	https := u.Scheme == "https"
	switch {
	case strings.HasPrefix(d.ID, "tls.") && d.ID != "tls.redirect.http" && !https:
		return "target is plain http"
	case d.ID == "hdr.hsts.missing" || d.ID == "hdr.hsts.weak":
		if !https {
			return "target is plain http"
		}
	case d.ID == "cookie.secure.missing" || d.ID == "cookie.prefix.unused":
		if !https {
			return "target is plain http"
		}
	case d.ID == "hdr.cache.sensitive":
		if len(in.Paths) == 0 {
			return "needs --path for pages that need login"
		}
	case d.ID == "tls.redirect.http":
		if in.HTTPURL == "" && !(https && (u.Port() == "" || u.Port() == "443")) {
			return "needs --http-url (plain http address of the same site)"
		}
		if in.HTTPURL == "" && !https {
			return "target is already plain http"
		}
	case d.ID == "redir.open":
		if len(in.RedirectURLs) == 0 {
			return "needs --redirect-url"
		}
	case d.ID == "auth.ratelimit.none" || d.ID == "res.bodylimit" || d.ID == "res.slowbody":
		if in.APIPath == "" {
			return "needs --api-path"
		}
	case d.ID == "auth.lockout.none" || d.ID == "auth.enum.response":
		if in.LoginURL == "" || in.TestUser == "" || len(in.LoginForm) == 0 {
			return "needs --login-url, --login-field and --test-user"
		}
	}
	return ""
}

// Plan lists what would run. It sends nothing.
func (e Engine) Plan(opts Options) (Plan, error) {
	o, u, err := e.normalise(opts)
	if err != nil {
		return Plan{}, err
	}
	defs, skipped := selection(o, u)
	p := Plan{Target: o.Decision.Host, Level: o.MaxLevel, Checks: defs, Skipped: skipped}
	total := 0
	for _, d := range defs {
		total += d.Requests
	}
	o.Budget.MaxRequests = budgetFor(o, defs)
	p.MaxRequests = min(total, o.Budget.MaxRequests)
	if len(defs) == 0 {
		p.Warnings = append(p.Warnings, "no check selected")
	}
	if total > o.Budget.MaxRequests {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the checks may need up to %d requests; the budget is %d, so the last ones may be skipped", total, o.Budget.MaxRequests))
	}
	return p, nil
}

func newRun(o Options, u *url.URL) *run {
	ctl := safety.DialControlFor(o.Decision, o.Safety)
	r := &run{opts: o, base: u, maxReq: o.Budget.MaxRequests, maxBytes: o.Budget.MaxBytesSent, bodyRead: o.Budget.MaxBytesPerReq,
		cache: map[string]*resp{}, handshakes: map[string]*hsResult{}}
	h, _ := safety.CanonHost(u.Hostname())
	r.host = h
	r.dialer = &net.Dialer{Timeout: 10 * time.Second, Control: ctl}
	r.pins = map[string]string{}
	r.tlsCfg = func() *tls.Config {
		return &tls.Config{ServerName: u.Hostname(), RootCAs: o.RootCAs, MinVersion: tls.VersionTLS12}
	}
	tr := &http.Transport{
		DialContext:            r.dial,
		TLSClientConfig:        r.tlsCfg(),
		TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{}, // HTTP/1.1 only: we need exact control of headers
		DisableKeepAlives:      true,
		Proxy:                  nil, // never through a proxy: the address checked is the address dialled
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 1 << 20,
	}
	r.client = &http.Client{Transport: tr, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r
}

// spend reserves one request and n request bytes, or says no. This is the only budget check.
func (r *run) spend(n int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.requests >= r.maxReq {
		return fmt.Errorf("%w: %d requests", ErrBudget, r.maxReq)
	}
	if r.bytes+n > r.maxBytes {
		return fmt.Errorf("%w: %d bytes", ErrBudget, r.maxBytes)
	}
	r.requests++
	r.bytes += n
	return nil
}

func (r *run) hostAllowed(host string) bool {
	return safety.AllowedRequestHost(r.opts.Decision, host, r.opts.Safety, r.opts.Test)
}

// allowedMethod: no mutating verbs except POST to an endpoint the owner named.
func (r *run) postAllowed(u *url.URL) bool {
	for _, p := range []string{r.opts.Inputs.APIPath, r.opts.Inputs.LoginURL} {
		if p == "" {
			continue
		}
		if t := r.abs(p); t != nil && t.Path == u.Path && t.Host == u.Host {
			return true
		}
	}
	return false
}

// abs resolves a path or URL against the target base.
func (r *run) abs(p string) *url.URL {
	ref, err := url.Parse(p)
	if err != nil {
		return nil
	}
	return r.base.ResolveReference(ref)
}

// req describes one probe.
type req struct {
	Method string
	URL    string
	Header map[string]string
	Body   []byte
	Pad    int // size of an X-Classload-Pad header value, for header-size probes
	Extra  int // number of extra small headers
}

// send is the single door to the network for HTTP probes.
func (r *run) send(ctx context.Context, q req) (*resp, error) {
	u, err := url.Parse(q.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("%w: bad url", ErrRefused)
	}
	if !r.hostAllowed(u.Host) {
		return nil, fmt.Errorf("%w: host %s", ErrRefused, u.Host)
	}
	switch q.Method {
	case "GET", "HEAD", "OPTIONS", "TRACE":
	case "POST":
		if !r.postAllowed(u) {
			return nil, fmt.Errorf("%w: POST only to the endpoint the owner named", ErrRefused)
		}
	default:
		return nil, fmt.Errorf("%w: method %s", ErrRefused, q.Method)
	}
	size := int64(len(q.Body) + q.Pad + len(q.URL) + 200 + q.Extra*40)
	for k, v := range q.Header {
		size += int64(len(k) + len(v) + 4)
	}
	if err := r.spend(size); err != nil {
		return nil, err
	}
	var body io.Reader
	if q.Body != nil {
		body = strings.NewReader(string(q.Body))
	}
	hr, err := http.NewRequestWithContext(ctx, q.Method, q.URL, body)
	if err != nil {
		return &resp{Err: err, URL: q.URL}, nil
	}
	hr.Header.Set("User-Agent", "classload-check/0.1 (owner-run security check)")
	hr.Header.Set("Accept", "*/*")
	for k, v := range q.Header {
		hr.Header.Set(k, v)
	}
	if q.Pad > 0 {
		hr.Header.Set("X-Classload-Pad", strings.Repeat("a", q.Pad))
	}
	for i := 0; i < q.Extra; i++ {
		hr.Header.Set(fmt.Sprintf("X-Classload-H%03d", i), "1234567890")
	}
	res, err := r.client.Do(hr)
	if err != nil {
		return &resp{Err: err, URL: q.URL}, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, int64(r.bodyRead)))
	return &resp{Status: res.StatusCode, Header: res.Header, Body: b, Proto: res.Proto, URL: q.URL}, nil
}

// get is a cached plain GET. Cached hits cost nothing and send nothing.
func (r *run) get(ctx context.Context, rawURL string) (*resp, error) {
	if c, ok := r.cache[rawURL]; ok {
		return c, nil
	}
	x, err := r.send(ctx, req{Method: "GET", URL: rawURL})
	if err == nil {
		r.cache[rawURL] = x
	}
	return x, err
}

// pages fetches the configured pages once.
func (r *run) pages(ctx context.Context) ([]*page, error) {
	if r.pagesDone {
		return r.pageCache, nil
	}
	paths := r.opts.Inputs.Paths
	if len(paths) == 0 {
		paths = []string{"/"}
	}
	for _, p := range paths {
		u := r.abs(p)
		if u == nil {
			continue
		}
		x, err := r.get(ctx, u.String())
		if err != nil {
			return r.pageCache, err
		}
		r.pageCache = append(r.pageCache, &page{Path: p, URL: u.String(), R: x})
	}
	r.pagesDone = true
	return r.pageCache, nil
}

func (r *run) counts() (int, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests, r.bytes
}

// Run executes the selected checks.
func (e Engine) Run(ctx context.Context, opts Options) (*Result, error) {
	s, err := e.NewSession(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	s.RunIDs(ctx, s.Pending())
	return s.Finish(), nil
}

// Worst returns true when a finding at or above sev exists.
func (res *Result) Worst(sev Severity) bool {
	for _, f := range res.Findings {
		if f.Severity.Rank() >= sev.Rank() {
			return true
		}
	}
	return false
}

var _ Runner = Engine{}
var _ = x509.NewCertPool

// dial resolves each host once, pins the first address, and from then on
// dials only that address. A name that changes its answer mid-run (DNS
// rebinding) therefore cannot move the run to another machine. The dialer's
// Control hook (safety.DialControlFor) still checks the pinned IP at connect
// time. The TLS server name and the Host header keep the original name.
func (r *run) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if net.ParseIP(host) != nil {
		return r.dialer.DialContext(ctx, network, addr)
	}
	r.pinMu.Lock()
	ip, ok := r.pins[host]
	if !ok {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			r.pinMu.Unlock()
			if err == nil {
				err = errors.New("no address")
			}
			return nil, err
		}
		pick := ips[0].IP
		for _, c := range ips { // prefer IPv4: simpler to reason about
			if c.IP.To4() != nil {
				pick = c.IP
				break
			}
		}
		ip = pick.String()
		r.pins[host] = ip
	}
	r.pinMu.Unlock()
	return r.dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
}
