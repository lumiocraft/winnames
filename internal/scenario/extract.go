package scenario

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// ExtractFrom lists the sources Extract understands.
var ExtractFrom = []string{"body_json", "body_regex", "header", "cookie", "status"}

// Extract pulls one value out of a response. The error says what was missing,
// for example "json path data.token not found", so a failed correlation is
// visible in the report instead of silently sending an empty value later.
func Extract(e spec.Extract, r proto.Response) (string, error) {
	switch e.From {
	case "status":
		return strconv.Itoa(r.Status), nil
	case "header":
		v := r.Header.Get(e.Expr)
		if v == "" {
			return "", fmt.Errorf("header %q not in the response", e.Expr)
		}
		return v, nil
	case "cookie":
		for _, c := range (&http.Response{Header: r.Header}).Cookies() {
			if c.Name == e.Expr {
				return c.Value, nil
			}
		}
		return "", fmt.Errorf("cookie %q not set by the response", e.Expr)
	case "body_regex":
		re, err := regexp.Compile(e.Expr)
		if err != nil {
			return "", fmt.Errorf("bad regex %q: %v", e.Expr, err)
		}
		m := re.FindSubmatch(r.Body)
		if m == nil {
			return "", fmt.Errorf("regex %q matched nothing in the body", e.Expr)
		}
		if len(m) < 2 {
			return string(m[0]), nil
		}
		return string(m[1]), nil
	case "body_json":
		v, err := JSONGet(r.Body, e.Expr)
		if err != nil {
			return "", err
		}
		return jsonString(v), nil
	}
	return "", fmt.Errorf("unknown extract source %q (use %s)", e.From, strings.Join(ExtractFrom, ", "))
}

// JSONGet reads a value by path: "data.items.0.id", "data.items[0].id" and a
// leading "$." are all accepted.
func JSONGet(body []byte, path string) (any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, fmt.Errorf("the body is empty, expected JSON for path %q", path)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("the body is not JSON (%v)", err)
	}
	segs, err := splitPath(path)
	if err != nil {
		return nil, err
	}
	for i, s := range segs {
		switch cur := v.(type) {
		case map[string]any:
			nv, ok := cur[s]
			if !ok {
				return nil, fmt.Errorf("json path %s not found (no key %q)", path, s)
			}
			v = nv
		case []any:
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 || n >= len(cur) {
				return nil, fmt.Errorf("json path %s not found (index %q, array has %d items)", path, s, len(cur))
			}
			v = cur[n]
		default:
			return nil, fmt.Errorf("json path %s not found (%s is not an object or array)", path, strings.Join(segs[:i], "."))
		}
	}
	return v, nil
}

func splitPath(p string) ([]string, error) {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, "$")
	p = strings.TrimPrefix(p, ".")
	if p == "" {
		return nil, nil
	}
	var segs []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			segs = append(segs, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '.':
			flush()
		case '[':
			flush()
			j := strings.IndexByte(p[i:], ']')
			if j < 0 {
				return nil, fmt.Errorf("json path %q: missing ]", p)
			}
			segs = append(segs, strings.Trim(p[i+1:i+j], `"'`))
			i += j
		default:
			cur.WriteByte(p[i])
		}
	}
	flush()
	return segs, nil
}

func jsonString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}
