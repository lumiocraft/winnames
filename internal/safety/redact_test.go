package safety

import (
	"net/http"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	h := http.Header{"Authorization": {"Bearer abc123456789"}, "Cookie": {"sid=1"}, "X-Request-Id": {"42"}, "X-Custom-Token": {"zzz"}}
	r := RedactHeader(h)
	for _, k := range []string{"Authorization", "Cookie", "X-Custom-Token"} {
		if r.Get(k) != Redacted {
			t.Errorf("%s not redacted: %q", k, r.Get(k))
		}
	}
	if r.Get("X-Request-Id") != "42" || h.Get("Authorization") == Redacted {
		t.Error("kept header changed or input mutated")
	}
	u := RedactURL("https://user:hunter2@api.example.org/p?api_key=SECRET1&page=2&access_token=T")
	if strings.Contains(u, "hunter2") || strings.Contains(u, "SECRET1") || strings.Contains(u, "=T") || !strings.Contains(u, "page=2") {
		t.Errorf("url: %s", u)
	}
	for _, in := range []string{"GET failed Authorization: Bearer abcdef123456", "password=hunter2 next", `{"token":"leakme99"}`, "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcd1234"} {
		out := RedactText(in)
		for _, leak := range []string{"abcdef123456", "leakme99", "hunter2", "eyJhbGci"} {
			if strings.Contains(out, leak) {
				t.Errorf("%q leaked %q: %s", in, leak, out)
			}
		}
	}
	if RedactText("status 200 in 12ms") != "status 200 in 12ms" {
		t.Error("harmless text changed")
	}
}
