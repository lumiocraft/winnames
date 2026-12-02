package cluster

import (
	"errors"
	"strings"
	"testing"
)

func TestSchemeHint(t *testing.T) {
	e := errors.New("Get x: http: server gave HTTP response to HTTPS client")
	if got := schemeHint("https://127.0.0.1:1", e); !strings.Contains(got.Error(), "use http://") {
		t.Fatalf("no hint: %v", got)
	}
	if got := schemeHint("http://127.0.0.1:1", e); got != e {
		t.Fatalf("hint added for an http url: %v", got)
	}
	other := errors.New("connection refused")
	if got := schemeHint("https://h:1", other); got != other {
		t.Fatalf("hint added for an unrelated error")
	}
}
