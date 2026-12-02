// Package safety decides whether a test may send traffic at all. It runs
// before the first request and again for every resolved host. Nothing in the
// engine bypasses it.
package safety

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// blocked hosts and all their subdomains are refused in every mode, even with
// a valid confirmation. Users can add their own with Options.Deny or the
// CLASSLOAD_DENY environment variable.
var blocked = []string{"duoforge.online"}

// Caps are the hard limits. Zero values mean "use the default". They can only
// be raised by passing explicit values from the command line (never from the
// test file), so a shared test file cannot unlock higher load.
type Caps struct {
	MaxVUs     int           // default 1000
	MaxRate    float64       // iterations per second across all scenarios, default 1000
	MaxRPS     float64       // estimated requests per second, default 2000
	MaxRunTime time.Duration // default 1h
}

// Defaults for Caps.
const (
	DefaultMaxVUs  = 1000
	DefaultMaxRate = 1000.0
	DefaultMaxRPS  = 2000.0
	DefaultMaxTime = time.Hour
)

// Options is everything the command line contributes to the decision.
type Options struct {
	YesHost   string   // value of --yes, must equal the target host:port
	Allowlist []string // from --allow and --allowlist-file
	Deny      []string // from --deny and CLASSLOAD_DENY
	Caps      Caps
	// RaisedCaps lists the flag names the user passed explicitly to lift a
	// cap, kept so reports can state it.
	RaisedCaps []string
}

// Decision is the result of Check.
type Decision struct {
	Host      string
	Local     bool
	Problems  []string // reasons the run is refused; empty means allowed
	Warnings  []string
	Effective Caps
}

// Err returns nil when the run is allowed.
func (d Decision) Err() error {
	if len(d.Problems) == 0 {
		return nil
	}
	return errors.New("refused: " + strings.Join(d.Problems, "; "))
}

// Check evaluates a test against the options. See the safety rows of
// docs/parity.md (70-77). The first version implements ownership, allowlist,
// blocklist and caps; redaction and dry-run live in their own files.
func Check(t *spec.Test, o Options) Decision {
	d := Decision{Effective: o.Caps}
	// Zero or negative means "default". A negative value must never read as "unlimited".
	if d.Effective.MaxVUs <= 0 {
		d.Effective.MaxVUs = DefaultMaxVUs
	}
	if d.Effective.MaxRate <= 0 {
		d.Effective.MaxRate = DefaultMaxRate
	}
	if d.Effective.MaxRPS <= 0 {
		d.Effective.MaxRPS = DefaultMaxRPS
	}
	if d.Effective.MaxRunTime <= 0 {
		d.Effective.MaxRunTime = DefaultMaxTime
	}
	u, err := url.Parse(t.Target.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		d.Problems = append(d.Problems, "target.base_url must be an http or https URL")
		return d
	}
	hostname, herr := CanonHost(u.Hostname())
	if herr != nil {
		d.Problems = append(d.Problems, "target host refused: "+herr.Error())
		return d
	}
	d.Host = hostname
	if p := u.Port(); p != "" {
		d.Host = net.JoinHostPort(hostname, p)
	}
	d.Local = IsLocal(hostname)

	deny := append(append([]string{}, blocked...), o.Deny...)
	if m := matchHost(hostname, deny); m != "" {
		d.Problems = append(d.Problems, fmt.Sprintf("host %s is on the blocklist", hostname))
		return d
	}
	if !d.Local {
		if !t.Safety.IOwnThis {
			d.Problems = append(d.Problems, "safety.i_own_this must be true for a non-local target")
		}
		if strings.ToLower(t.Safety.Host) != d.Host {
			d.Problems = append(d.Problems, fmt.Sprintf("safety.host must equal the target host %s", d.Host))
		}
		if strings.ToLower(o.YesHost) != d.Host {
			d.Problems = append(d.Problems, fmt.Sprintf("pass --yes %s on the command line to confirm the target", d.Host))
		}
		if len(o.Allowlist) == 0 {
			d.Problems = append(d.Problems, "a non-local target must also be listed in an allowlist given on the command line (--allow or --allowlist-file)")
		} else if matchHost(hostname, o.Allowlist) == "" {
			d.Problems = append(d.Problems, fmt.Sprintf("host %s is not on the allowlist", hostname))
		}
	}
	for _, e := range append(append([]string{}, o.Allowlist...), t.Safety.Allowlist...) {
		if err := ValidAllowEntry(e); err != nil {
			d.Problems = append(d.Problems, fmt.Sprintf("allowlist entry %q refused: %v", e, err))
		}
	}
	checkWorkload(t, &d)
	if len(t.Safety.Allowlist) > 0 {
		d.Warnings = append(d.Warnings, "safety.allowlist in the test file is ignored: only --allow or --allowlist-file widen what a run may reach")
	}
	return d
}

// AllowedRequestHost reports whether a request may go to host (used for
// absolute URLs and redirects): the target host, local hosts, or the command
// line allowlist. The test file's allowlist never counts. Blocked hosts are
// refused first, after the same normalisation the transport applies.
func AllowedRequestHost(d Decision, host string, o Options, t *spec.Test) bool {
	hn, err := CanonHost(hostOnly(host))
	if err != nil {
		return false
	}
	if matchHost(hn, append(append([]string{}, blocked...), o.Deny...)) != "" {
		return false
	}
	if d.Host != "" && hostOnly(d.Host) == hn {
		return true
	}
	if IsLocal(hn) {
		return d.Local
	}
	return matchHost(hn, o.Allowlist) != ""
}

// CanonHost returns the form of a hostname that the transport and the
// resolver will use: lower case, no trailing dot. Anything that net/http would
// rewrite before dialing (non-ASCII, which IDNA maps full stops in, percent
// escapes, spaces, backslashes) is refused instead of guessed at; write
// internationalised names as punycode (xn--...).
func CanonHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if h == "" {
		return "", errors.New("empty host")
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if c >= 0x80 {
			return "", errors.New("non-ASCII host name, use punycode (xn--)")
		}
		if c <= 0x20 || c == '%' || c == '\\' || c == '@' || c == '/' || c == '?' || c == '#' {
			return "", errors.New("illegal character in host")
		}
	}
	if strings.HasSuffix(h, ".") {
		return "", errors.New("multiple trailing dots")
	}
	return h, nil
}

// ValidAllowEntry rejects allowlist entries that would match far more than one
// site: single labels such as "com" or "org", wildcards, bare dots and IP
// ranges. Use a registrable domain or an exact host or IP.
func ValidAllowEntry(e string) error {
	e = strings.ToLower(strings.TrimSpace(e))
	if e == "" {
		return errors.New("empty")
	}
	if strings.ContainsAny(e, "*/ :") || strings.HasPrefix(e, ".") {
		return errors.New("write a plain host name, no wildcard, dot prefix, scheme, port or path")
	}
	if net.ParseIP(e) != nil || e == "localhost" {
		return nil
	}
	if !strings.Contains(e, ".") {
		return errors.New("single-label entry would match a whole top-level domain")
	}
	return nil
}

func hostOnly(h string) string {
	if x, _, err := net.SplitHostPort(h); err == nil {
		return x
	}
	return h
}

// IsLocal is true for localhost and loopback addresses only. Private ranges
// (10.x, 192.168.x) are not treated as local: they need confirmation too.
func IsLocal(hostname string) bool {
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func matchHost(hostname string, list []string) string {
	for _, e := range list {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if hostname == e || strings.HasSuffix(hostname, "."+e) {
			return e
		}
	}
	return ""
}
