package scenario

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// CheckKinds lists the check kinds with what Expr and Value mean.
//
//	status            Value is the exact status code
//	status_in         Value is a list such as "200,201,204" or a class like "2xx"
//	body_contains     Value is the text that must be in the body
//	body_not_contains Value is the text that must not be in the body
//	body_regex        Value is a regex that must match the body
//	json_eq           Expr is a json path, Value the expected value (as text)
//	json_exists       Expr is a json path that must exist
//	latency_lt        Value is a duration such as "300ms"; compares the request's own time (End - Start)
//	header_eq         Expr is the header name, Value its exact value
//	header_contains   Expr is the header name, Value text it must contain
var CheckKinds = []string{"status", "status_in", "body_contains", "body_not_contains", "body_regex", "json_eq", "json_exists", "latency_lt", "header_eq", "header_contains"}

// Eval runs one check against a response. A check never aborts the run; it
// returns pass or fail with a short reason for the failure samples.
// A transport error (no response) fails every check with that error.
func Eval(c spec.Check, r proto.Response) (bool, string) {
	if r.Err != "" {
		return false, "no response (" + string(r.Err) + ")"
	}
	switch c.Kind {
	case "status":
		want, err := strconv.Atoi(strings.TrimSpace(c.Value))
		if err != nil {
			return false, "bad status value " + strconv.Quote(c.Value)
		}
		return r.Status == want, fmt.Sprintf("status %d, wanted %d", r.Status, want)
	case "status_in":
		for _, p := range strings.Split(c.Value, ",") {
			p = strings.ToLower(strings.TrimSpace(p))
			if len(p) == 3 && p[1:] == "xx" && p[0] >= '1' && p[0] <= '5' {
				if r.Status/100 == int(p[0]-'0') {
					return true, ""
				}
			} else if n, err := strconv.Atoi(p); err == nil && n == r.Status {
				return true, ""
			}
		}
		return false, fmt.Sprintf("status %d not in %s", r.Status, c.Value)
	case "body_contains":
		return strings.Contains(string(r.Body), c.Value), fmt.Sprintf("body does not contain %q", clip(c.Value))
	case "body_not_contains":
		return !strings.Contains(string(r.Body), c.Value), fmt.Sprintf("body contains %q", clip(c.Value))
	case "body_regex":
		re, err := regexp.Compile(c.Value)
		if err != nil {
			return false, "bad regex: " + err.Error()
		}
		return re.Match(r.Body), fmt.Sprintf("body does not match %q", clip(c.Value))
	case "json_exists":
		_, err := JSONGet(r.Body, c.Expr)
		if err != nil {
			return false, err.Error()
		}
		return true, ""
	case "json_eq":
		v, err := JSONGet(r.Body, c.Expr)
		if err != nil {
			return false, err.Error()
		}
		got := jsonString(v)
		return got == c.Value, fmt.Sprintf("%s is %q, wanted %q", c.Expr, clip(got), clip(c.Value))
	case "latency_lt":
		d, err := time.ParseDuration(strings.TrimSpace(c.Value))
		if err != nil {
			return false, "bad duration " + strconv.Quote(c.Value)
		}
		got := r.End.Sub(r.Start)
		return got < d, fmt.Sprintf("took %s, limit %s", got.Round(time.Millisecond), d)
	case "header_eq":
		got := r.Header.Get(c.Expr)
		return got == c.Value, fmt.Sprintf("header %s is %q, wanted %q", c.Expr, clip(got), clip(c.Value))
	case "header_contains":
		got := r.Header.Get(c.Expr)
		return strings.Contains(got, c.Value), fmt.Sprintf("header %s is %q, wanted it to contain %q", c.Expr, clip(got), clip(c.Value))
	}
	return false, "unknown check kind " + strconv.Quote(c.Kind)
}
