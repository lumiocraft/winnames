package safety

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const Redacted = "[redacted]"

var secretHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true,
	"x-api-key": true, "x-auth-token": true, "x-csrf-token": true, "x-xsrf-token": true,
	"x-amz-security-token": true, "x-goog-api-key": true,
}

var secretWords = []string{"token", "secret", "password", "passwd", "pwd", "apikey", "api_key", "api-key", "auth", "session", "sig", "signature", "credential", "key", "jwt", "bearer"}

// SecretName reports whether a header, query or field name looks like it holds
// a credential.
func SecretName(name string) bool {
	n := strings.ToLower(name)
	if secretHeaders[n] {
		return true
	}
	for _, w := range secretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// RedactHeader returns a copy of h with secret values replaced.
func RedactHeader(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		if SecretName(k) {
			out[k] = []string{Redacted}
			continue
		}
		out[k] = append([]string(nil), v...)
	}
	return out
}

// RedactURL hides userinfo passwords and secret-looking query values.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return RedactText(raw)
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), Redacted)
		}
	}
	q := u.Query()
	changed := false
	for k := range q {
		if SecretName(k) {
			q[k] = []string{Redacted}
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

var textPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`),
	regexp.MustCompile(`(?i)\b((?:[a-z0-9_-]*(?:token|secret|password|passwd|apikey|api_key|key|auth|session|sig)[a-z0-9_-]*))["']?\s*[=:]\s*("[^"]*"|'[^']*'|[^\s&;,"']+)`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`),
}

// RedactText scrubs free text (log lines, error messages): bearer or basic
// credentials, name=value pairs with secret-looking names, and JWTs.
func RedactText(s string) string {
	s = textPatterns[0].ReplaceAllString(s, "$1 "+Redacted)
	s = textPatterns[1].ReplaceAllString(s, "$1="+Redacted)
	s = textPatterns[2].ReplaceAllString(s, Redacted)
	return s
}
