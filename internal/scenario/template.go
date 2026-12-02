package scenario

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	mrand "math/rand"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Env is what Render needs from the running virtual user.
type Env struct {
	Lookup func(name string) (string, bool) // variables, extracted values, feeder fields as "feeder.field"
	Rand   *mrand.Rand                      // nil uses the global source
	VU     int
	Iter   int
	Now    func() time.Time // nil means time.Now
}

// Functions usable as {{name args}}. Names without arguments that match a
// builtin below are builtins, everything else is looked up as a variable.
var funcs = map[string]struct{ min, max int }{
	"uuid": {0, 0}, "random_int": {2, 2}, "random_string": {1, 1}, "random_hex": {1, 1},
	"random_email": {0, 0}, "pick": {1, 64}, "timestamp": {0, 0}, "timestamp_ms": {0, 0},
	"iso_time": {0, 0}, "urlencode": {1, 1}, "vu": {0, 0}, "iter": {0, 0},
}

// IsBuiltin reports whether name is a template builtin (and so cannot be a variable name).
func IsBuiltin(name string) bool { _, ok := funcs[name]; return ok }

type part struct {
	lit   string
	name  string
	args  []string
	isTag bool
}

func parse(s string) ([]part, error) {
	var out []part
	for len(s) > 0 {
		i := strings.Index(s, "{{")
		if i < 0 {
			out = append(out, part{lit: s})
			break
		}
		if i > 0 {
			out = append(out, part{lit: s[:i]})
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			return nil, fmt.Errorf("unclosed {{ in %q", clip(s[i:]))
		}
		inner := strings.TrimSpace(s[i+2 : i+j])
		f := strings.Fields(inner)
		if len(f) == 0 {
			return nil, fmt.Errorf("empty {{ }} in %q", clip(s))
		}
		out = append(out, part{name: f[0], args: f[1:], isTag: true})
		s = s[i+j+2:]
	}
	return out, nil
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// Refs returns the variable names a template reads (builtins are not included)
// and an error when the template is malformed or calls a builtin wrongly.
func Refs(s string) ([]string, error) {
	ps, err := parse(s)
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, p := range ps {
		if !p.isTag {
			continue
		}
		if fn, ok := funcs[p.name]; ok {
			if len(p.args) < fn.min || len(p.args) > fn.max {
				return nil, fmt.Errorf("{{%s}} takes %s", p.name, argText(fn.min, fn.max))
			}
			if p.name == "urlencode" {
				refs = append(refs, p.args[0])
			}
			continue
		}
		if len(p.args) > 0 {
			return nil, fmt.Errorf("{{%s ...}} is not a known function (known: %s)", p.name, strings.Join(sortedKeys(funcs), ", "))
		}
		refs = append(refs, p.name)
	}
	return refs, nil
}

func argText(min, max int) string {
	if min == max {
		return fmt.Sprintf("%d argument(s)", min)
	}
	return fmt.Sprintf("%d to %d arguments", min, max)
}

// Render fills {{...}} in s. An unknown variable is an error, never an empty
// string: sending a request with a hole in it hides the real problem.
func Render(s string, env Env) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	ps, err := parse(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range ps {
		if !p.isTag {
			b.WriteString(p.lit)
			continue
		}
		v, err := evalTag(p, env)
		if err != nil {
			return "", err
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e Env) intn(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if e.Rand != nil {
		return e.Rand.Int63n(n)
	}
	return mrand.Int63n(n)
}

const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func evalTag(p part, env Env) (string, error) {
	if _, ok := funcs[p.name]; !ok {
		if len(p.args) > 0 {
			return "", fmt.Errorf("{{%s ...}} is not a known function", p.name)
		}
		if env.Lookup != nil {
			if v, ok := env.Lookup(p.name); ok {
				return v, nil
			}
		}
		return "", fmt.Errorf("variable %q is not set", p.name)
	}
	switch p.name {
	case "urlencode":
		// {{urlencode feeder.field}}: the variable's value, query-escaped.
		// Feeder values are NOT encoded automatically; put this around any
		// value that can hold spaces, &, = or non-ASCII inside a URL.
		if env.Lookup != nil {
			if v, ok := env.Lookup(p.args[0]); ok {
				return url.QueryEscape(v), nil
			}
		}
		return "", fmt.Errorf("variable %q is not set (in {{urlencode %s}})", p.args[0], p.args[0])
	case "vu":
		return strconv.Itoa(env.VU), nil
	case "iter":
		return strconv.Itoa(env.Iter), nil
	case "timestamp":
		return strconv.FormatInt(env.now().Unix(), 10), nil
	case "timestamp_ms":
		return strconv.FormatInt(env.now().UnixMilli(), 10), nil
	case "iso_time":
		return env.now().UTC().Format(time.RFC3339), nil
	case "uuid":
		var b [16]byte
		fill(env, b[:])
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		h := hex.EncodeToString(b[:])
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
	case "random_int":
		lo, e1 := strconv.ParseInt(p.args[0], 10, 64)
		hi, e2 := strconv.ParseInt(p.args[1], 10, 64)
		if e1 != nil || e2 != nil || hi < lo {
			return "", fmt.Errorf("{{random_int %s %s}} needs two whole numbers, low then high", p.args[0], p.args[1])
		}
		return strconv.FormatInt(lo+env.intn(hi-lo+1), 10), nil
	case "random_string", "random_hex":
		n, err := strconv.Atoi(p.args[0])
		if err != nil || n < 1 || n > 4096 {
			return "", fmt.Errorf("{{%s N}} needs N between 1 and 4096", p.name)
		}
		set := alnum
		if p.name == "random_hex" {
			set = "0123456789abcdef"
		}
		out := make([]byte, n)
		for i := range out {
			out[i] = set[env.intn(int64(len(set)))]
		}
		return string(out), nil
	case "random_email":
		// example.test is reserved (RFC 2606): these never reach a real mailbox
		return "user" + strconv.FormatInt(env.intn(1e9), 10) + "@example.test", nil
	case "pick":
		return p.args[env.intn(int64(len(p.args)))], nil
	}
	return "", fmt.Errorf("unhandled builtin %s", p.name)
}

func fill(env Env, b []byte) {
	if env.Rand != nil {
		for i := range b {
			b[i] = byte(env.Rand.Intn(256))
		}
		return
	}
	if _, err := rand.Read(b); err != nil {
		n, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
		for i := range b {
			b[i] = byte(n.Int64() >> (uint(i) % 8))
		}
	}
}
