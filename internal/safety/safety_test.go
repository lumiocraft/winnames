package safety

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

func tst(base string) *spec.Test { return &spec.Test{Target: spec.Target{BaseURL: base}} }

func TestLocalNeedsNothing(t *testing.T) {
	for _, b := range []string{"http://localhost:8787", "http://127.0.0.1:9000", "https://sub.localhost"} {
		if err := Check(tst(b), Options{}).Err(); err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
}

func TestRemoteNeedsEverything(t *testing.T) {
	x := tst("https://shop.example.org")
	d := Check(x, Options{})
	if d.Err() == nil || len(d.Problems) < 4 {
		t.Fatalf("expected 4 problems, got %v", d.Problems)
	}
	x.Safety = spec.Safety{IOwnThis: true, Host: "shop.example.org"}
	d = Check(x, Options{YesHost: "shop.example.org", Allowlist: []string{"example.org"}})
	if err := d.Err(); err != nil {
		t.Fatalf("fully confirmed run refused: %v", err)
	}
	d = Check(x, Options{YesHost: "other.example.org", Allowlist: []string{"example.org"}})
	if d.Err() == nil || !strings.Contains(d.Err().Error(), "--yes") {
		t.Errorf("wrong --yes accepted: %v", d.Err())
	}
}

func TestBlocklistWinsOverConfirmation(t *testing.T) {
	for _, b := range []string{"https://duoforge.online", "https://www.duoforge.online/x", "https://api.duoforge.online"} {
		x := tst(b)
		x.Safety = spec.Safety{IOwnThis: true, Host: strings.TrimPrefix(strings.SplitN(b, "/", 4)[2], "")}
		d := Check(x, Options{YesHost: x.Safety.Host, Allowlist: []string{"duoforge.online"}})
		if d.Err() == nil || !strings.Contains(d.Err().Error(), "blocklist") {
			t.Errorf("%s not blocked: %v", b, d.Err())
		}
	}
	if Check(tst("https://notduoforge.online"), Options{}).Err() == nil {
		t.Error("remote host without confirmation allowed")
	}
}

func TestUserDeny(t *testing.T) {
	d := Check(tst("http://localhost:1"), Options{Deny: []string{"localhost"}})
	if d.Err() == nil {
		t.Error("user deny ignored")
	}
}
