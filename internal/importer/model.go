// Package importers turns recorded or documented traffic (HAR, curl, OpenAPI,
// Postman) into classload scenarios, and records traffic through a local proxy.
//
// Safety rules built in:
//   - an origin is never baked in as a default unless it is loopback; the
//     scenario gets ${BASE_URL} and the user fills it in on purpose
//   - secrets found in the source are replaced by ${ENV_NAME} placeholders
//   - hosts on the permanent exclusion list are refused
package importer

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// Header is one request header in recorded order.
type Header struct{ Name, Value string }

// Step is one request of a scenario.
type Step struct {
	Name         string
	Method       string
	URL          string // may contain ${BASE_URL} and ${VAR}
	Headers      []Header
	Body         string
	BodyFile     string // set when the source referenced a file; Body is empty then
	Think        time.Duration
	ExpectStatus int
	Group        string
	Note         string
	Extracts     []spec.Extract
}

// KV is a named variable.
type KV struct{ Name, Value string }

// Scenario is the importer output, before it is written as YAML.
type Scenario struct {
	Name      string
	Source    string // "har", "curl", "openapi", "postman", "recording"
	Variables []KV   // ${NAME} values that ship with the scenario
	Env       []string
	Steps     []Step
	Warnings  []string
	Origins   map[string]string // variable name -> original origin, informational only
}

// Options shared by all importers.
type Options struct {
	Name          string
	IncludeStatic bool          // HAR: keep images, css, fonts, scripts
	MaxThink      time.Duration // HAR: cap on think time (default 10s)
	NoThink       bool          // HAR: ignore recorded gaps
	MinThink      time.Duration // HAR: gaps shorter than this become zero (default 100ms)
	SkipGroups    []string      // Postman folder names to skip
	Correlate     bool          // HAR: apply correlation (extract + reuse) instead of only suggesting it
	PostmanEnv    []byte        // Postman environment file (JSON) to read variables from
	Tags          []string      // OpenAPI: only operations with one of these tags
}

func (o *Options) defaults() {
	if o.MaxThink == 0 {
		o.MaxThink = 10 * time.Second
	}
	if o.MinThink == 0 {
		o.MinThink = 100 * time.Millisecond
	}
}

// ---- safety: exclusion list and loopback ----

// excludedHosts can never be turned into a scenario target. The list is part
// of the project rules and is not configurable here.
var excludedHosts = []string{"duoforge.online"}

// IsExcludedHost reports whether host (or a subdomain of it) is on the
// permanent exclusion list.
func IsExcludedHost(host string) bool {
	// net/http maps these full stops to "." (IDNA) before dialing, so they must
	// not hide an excluded name.
	host = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".").Replace(host)
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	for _, e := range excludedHosts {
		if h == e || strings.HasSuffix(h, "."+e) {
			return true
		}
	}
	return false
}

// IsLoopbackHost reports whether host is localhost or a loopback address.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ExcludedError is returned when a source points at an excluded host.
type ExcludedError struct{ Host string }

func (e *ExcludedError) Error() string {
	return fmt.Sprintf("refusing to import: host %q is on the permanent exclusion list and can never be a load-test target", e.Host)
}

// ---- origin handling ----

type originMap struct {
	vars  map[string]string // origin -> variable name
	order []string
}

func newOriginMap() *originMap { return &originMap{vars: map[string]string{}} }

// varFor returns the variable name for an origin such as https://api.example.test:8443.
func (m *originMap) varFor(origin string) string {
	if v, ok := m.vars[origin]; ok {
		return v
	}
	name := "BASE_URL"
	if len(m.order) > 0 {
		name = "BASE_URL_" + strconv.Itoa(len(m.order)+1)
	}
	m.vars[origin] = name
	m.order = append(m.order, origin)
	return name
}

// rewrite replaces the origin of an absolute URL with ${VAR}. Relative URLs
// and URLs that already start with a ${...} variable are returned unchanged.
func (m *originMap) rewrite(raw string) (string, error) {
	if strings.HasPrefix(raw, "${") || strings.HasPrefix(raw, "{{") || strings.HasPrefix(raw, "/") {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw, fmt.Errorf("cannot read URL %q", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ws" && u.Scheme != "wss" {
		return raw, fmt.Errorf("unsupported URL scheme in %q", raw)
	}
	if IsExcludedHost(u.Hostname()) {
		return "", &ExcludedError{Host: u.Hostname()}
	}
	origin := u.Scheme + "://" + u.Host
	v := m.varFor(origin)
	rest := strings.TrimPrefix(raw, origin)
	if rest == "" {
		rest = "/"
	}
	return "${" + v + "}" + rest, nil
}

// finish writes variables: loopback origins become defaults, others stay empty.
func (m *originMap) finish(sc *Scenario) {
	sc.Origins = map[string]string{}
	for _, origin := range m.order {
		name := m.vars[origin]
		u, _ := url.Parse(origin)
		def := ""
		if u != nil && IsLoopbackHost(u.Hostname()) {
			def = origin
		} else {
			sc.Warnings = append(sc.Warnings, fmt.Sprintf("${%s} was %s in the source. It is left EMPTY on purpose: set it only to a system you own or may test (classload asks you to confirm ownership for non-local targets).", name, origin))
		}
		sc.Variables = append([]KV{{name, def}}, sc.Variables...)
		sc.Origins[name] = origin
	}
	sort.SliceStable(sc.Variables, func(i, j int) bool { return sc.Variables[i].Name < sc.Variables[j].Name })
}

// ---- secrets ----

var secretNameRe = regexp.MustCompile(`(?i)(pass(word|wd)?|secret|token|api[_-]?key|apikey|access[_-]?key|auth|credential|private[_-]?key|session[_-]?id|signature)`)

// sensitiveHeaders always carry credentials.
var sensitiveHeaders = map[string]string{
	"authorization": "AUTH_TOKEN", "proxy-authorization": "PROXY_AUTH", "x-api-key": "API_KEY", "api-key": "API_KEY",
	"x-auth-token": "AUTH_TOKEN", "x-access-token": "ACCESS_TOKEN", "x-amz-security-token": "AWS_SESSION_TOKEN",
}

type secrets struct {
	env   []string
	seen  map[string]bool
	count int
}

func newSecrets() *secrets { return &secrets{seen: map[string]bool{}} }

func envName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "_") {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		out = "SECRET"
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "V_" + out
	}
	return out
}

func (s *secrets) use(name string) string {
	name = envName(name)
	if !s.seen[name] {
		s.seen[name] = true
		s.env = append(s.env, name)
	}
	s.count++
	return "${" + name + "}"
}

// header rewrites a header value if it carries a credential.
func (s *secrets) header(name, value string) string {
	ln := strings.ToLower(name)
	if ln == "authorization" || ln == "proxy-authorization" {
		fields := strings.SplitN(strings.TrimSpace(value), " ", 2)
		if len(fields) == 2 {
			scheme := strings.ToLower(fields[0])
			switch scheme {
			case "bearer":
				return fields[0] + " " + s.use("AUTH_TOKEN")
			case "basic":
				return fields[0] + " " + s.use("AUTH_BASIC")
			default:
				return fields[0] + " " + s.use("AUTH_"+strings.ToUpper(scheme))
			}
		}
		return s.use("AUTH_TOKEN")
	}
	if env, ok := sensitiveHeaders[ln]; ok {
		return s.use(env)
	}
	if strings.HasPrefix(value, "${") {
		return value
	}
	if secretNameRe.MatchString(name) && !strings.HasPrefix(ln, "x-forwarded") && ln != "www-authenticate" && ln != "authentication-info" {
		return s.use(name)
	}
	return value
}

var jsonSecretRe = regexp.MustCompile(`("([^"\\]*)"\s*:\s*)"((?:[^"\\]|\\.)*)"`)
var formSecretRe = regexp.MustCompile(`(^|&)([^=&]+)=([^&]*)`)

// body rewrites credential values in a JSON or urlencoded body, keeping order.
func (s *secrets) body(body, contentType string) string {
	if body == "" {
		return body
	}
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "json") || strings.HasPrefix(strings.TrimSpace(body), "{") || strings.HasPrefix(strings.TrimSpace(body), "["):
		return jsonSecretRe.ReplaceAllStringFunc(body, func(m string) string {
			sm := jsonSecretRe.FindStringSubmatch(m)
			if secretNameRe.MatchString(sm[2]) && sm[3] != "" && !strings.HasPrefix(sm[3], "${") {
				return sm[1] + `"` + s.use(sm[2]) + `"`
			}
			return m
		})
	case strings.Contains(ct, "x-www-form-urlencoded"):
		return formSecretRe.ReplaceAllStringFunc(body, func(m string) string {
			sm := formSecretRe.FindStringSubmatch(m)
			if secretNameRe.MatchString(sm[2]) && sm[3] != "" && !strings.HasPrefix(sm[3], "${") {
				return sm[1] + sm[2] + "=" + s.use(sm[2])
			}
			return m
		})
	}
	return body
}

// query rewrites credential-looking query parameters in a URL.
func (s *secrets) query(raw string) string {
	i := strings.IndexByte(raw, '?')
	if i < 0 {
		return raw
	}
	frag := ""
	q := raw[i+1:]
	if j := strings.IndexByte(q, '#'); j >= 0 {
		frag, q = q[j:], q[:j]
	}
	q = formSecretRe.ReplaceAllStringFunc(q, func(m string) string {
		sm := formSecretRe.FindStringSubmatch(m)
		if secretNameRe.MatchString(sm[2]) && sm[3] != "" && !strings.HasPrefix(sm[3], "${") && !strings.HasPrefix(sm[3], "{{") {
			return sm[1] + sm[2] + "=" + s.use(sm[2])
		}
		return m
	})
	return raw[:i+1] + q + frag
}

func (s *secrets) finish(sc *Scenario) {
	sc.Env = append(sc.Env, s.env...)
	if s.count > 0 {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("%d credential value(s) from the source were replaced by environment placeholders (%s). The real values were not written to the scenario.", s.count, strings.Join(s.env, ", ")))
	}
}

var correlationRe = regexp.MustCompile(`(?i)(csrf|xsrf|authenticity_token|__requestverificationtoken|nonce|viewstate|state=)`)

func warnCorrelation(sc *Scenario, step *Step) {
	hay := step.URL + " " + step.Body
	for _, h := range step.Headers {
		hay += " " + h.Name
	}
	if correlationRe.MatchString(hay) {
		sc.Warnings = append(sc.Warnings, fmt.Sprintf("step %q carries a CSRF/nonce style value that changes per session. It will be rejected on replay until you extract it from an earlier response.", step.Name))
	}
}

// ---- shared header filtering ----

var dropHeaders = map[string]bool{
	"host": true, "content-length": true, "connection": true, "keep-alive": true, "accept-encoding": true,
	"transfer-encoding": true, "te": true, "upgrade": true, "priority": true, "upgrade-insecure-requests": true,
	"proxy-connection": true, "expect": true, "http2-settings": true,
}

// keepHeader reports whether a recorded header belongs in the scenario.
func keepHeader(name string) bool {
	ln := strings.ToLower(name)
	if strings.HasPrefix(ln, ":") || strings.HasPrefix(ln, "sec-") || dropHeaders[ln] {
		return false
	}
	return true
}

var staticExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".svg": true, ".ico": true,
	".css": true, ".js": true, ".mjs": true, ".map": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true, ".mp4": true, ".webm": true, ".mp3": true}

func isStaticURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	if i := strings.LastIndexByte(p, '.'); i >= 0 {
		return staticExt[p[i:]]
	}
	return false
}

func fmtDur(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	s := d.Seconds()
	if s == float64(int64(s)) {
		return fmt.Sprintf("%ds", int64(s))
	}
	return strconv.FormatFloat(s, 'f', 1, 64) + "s"
}
