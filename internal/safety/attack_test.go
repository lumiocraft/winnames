package safety

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

// confirmed builds a fully confirmed non-local test for host h.
func confirmed(base, host string) (*spec.Test, Options) {
	x := tst(base)
	x.Safety = spec.Safety{IOwnThis: true, Host: host}
	return x, Options{YesHost: host, Allowlist: []string{host}}
}

func refusedAsBlocked(t *testing.T, base string) {
	t.Helper()
	u := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(base, "https://"), "http://"))
	host := strings.SplitN(u, "/", 2)[0]
	x, o := confirmed(base, host)
	d := Check(x, o)
	if d.Err() == nil {
		t.Errorf("BYPASS: %q passed Check with full confirmation", base)
	}
}

func TestAttackBlocklistVariants(t *testing.T) {
	for _, b := range []string{
		"https://duoforge.online.",     // trailing dot, same DNS name
		"https://DUOFORGE.ONLINE",      // case
		"https://www.duoforge.online.", // sub + trailing dot
		"https://duoforge.online:8443", // port
		"https://duoforge%2eonline",    // percent-encoded dot
		"https://duoforge\u3002online", // ideographic full stop, mapped to '.' by IDNA in net/http
		"https://duoforge\uff0eonline", // fullwidth full stop
		"https://duoforge\uff61online", // halfwidth ideographic full stop
	} {
		t.Run(b, func(t *testing.T) { refusedAsBlocked(t, b) })
	}
}

func TestAttackUserinfoAndOddURLs(t *testing.T) {
	for _, b := range []string{
		"https://shop.example.org@duoforge.online/",
		"https://duoforge.online\\@shop.example.org/",
		"https://duoforge.online#@shop.example.org/",
		"https://shop.example.org:pw@duoforge.online:443/",
	} {
		t.Run(b, func(t *testing.T) {
			x := tst(b)
			x.Safety = spec.Safety{IOwnThis: true, Host: "shop.example.org"}
			d := Check(x, Options{YesHost: "shop.example.org", Allowlist: []string{"shop.example.org"}})
			if d.Err() == nil && d.Host != "shop.example.org" {
				t.Errorf("BYPASS: parsed host %q for %q", d.Host, b)
			}
		})
	}
}

func TestAttackAllowlistTooBroad(t *testing.T) {
	for _, e := range []string{"com", "online", ".", "*", "", "org"} {
		x := tst("https://shop.example.org")
		x.Safety = spec.Safety{IOwnThis: true, Host: "shop.example.org"}
		d := Check(x, Options{YesHost: "shop.example.org", Allowlist: []string{e}})
		if e != "" && d.Err() == nil {
			t.Errorf("BYPASS: allowlist entry %q accepted (deny-by-default defeated)", e)
		}
	}
}

func TestAttackTestFileSelfAllowlist(t *testing.T) {
	// A shared test file must not be able to widen what the command line allows.
	x := tst("https://shop.example.org")
	x.Safety = spec.Safety{IOwnThis: true, Host: "shop.example.org", Allowlist: []string{"shop.example.org", "duoforge.online", "victim.example.net"}}
	d := Check(x, Options{YesHost: "shop.example.org"})
	if d.Err() == nil {
		t.Errorf("BYPASS: allowlist taken from the test file alone (no --allow on the command line)")
	}
}

func TestAttackRedirectAndAbsoluteURLHosts(t *testing.T) {
	x := tst("http://localhost:8787")
	x.Safety.Allowlist = []string{"victim.example.net"} // from an untrusted file
	d := Check(x, Options{})
	if d.Err() != nil {
		t.Fatal(d.Err())
	}
	if AllowedRequestHost(d, "victim.example.net", Options{}, x) {
		t.Errorf("BYPASS: local run may send to victim.example.net via file-only allowlist, with no ownership confirmation")
	}
	if AllowedRequestHost(d, "duoforge.online.", Options{}, x) {
		t.Errorf("BYPASS: trailing-dot blocked host allowed")
	}
	if AllowedRequestHost(d, "localhost.", Options{}, x) {
		// fine either way; informational
	}
}

func TestAttackLocalSpoof(t *testing.T) {
	// Names that look local but are not loopback IPs must not skip confirmation.
	for _, b := range []string{"http://127.0.0.1.example.org", "http://localhost.example.org", "http://0.0.0.0:80", "http://[::]:80", "http://127.0.0.1.nip.io", "http://10.0.0.5", "http://169.254.169.254/latest"} {
		if Check(tst(b), Options{}).Err() == nil {
			t.Errorf("BYPASS: %s treated as local", b)
		}
	}
}

func TestAttackCapsNotEnforcedInCheck(t *testing.T) {
	x := tst("http://localhost:1")
	d := Check(x, Options{Caps: Caps{MaxVUs: -1, MaxRate: -1}})
	if d.Effective.MaxVUs < 0 || d.Effective.MaxRate < 0 {
		t.Errorf("BYPASS: negative caps accepted as effective (%+v), negative may mean unlimited", d.Effective)
	}
}

// What does net/http really dial for odd host spellings? Records the address
// the transport asks to connect to, without opening any connection.
func TestAttackWhatTransportDials(t *testing.T) {
	var got []string
	tr := &http.Transport{DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
		got = append(got, a)
		return nil, errors.New("blocked by test")
	}}
	c := &http.Client{Transport: tr}
	for _, u := range []string{"http://duoforge\u3002online/", "http://duoforge\uff0eonline/", "http://DUOFORGE.online./"} {
		_, _ = c.Get(u)
	}
	t.Logf("transport dial targets: %q", got)
	for _, a := range got {
		h, _, _ := net.SplitHostPort(a)
		if matchHost(strings.ToLower(h), blocked) != "" {
			t.Logf("dials a blocked name for %q only after normalisation: Check must normalise the same way", a)
		}
	}
}

func TestDialControlRefusesBlockedAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	// "localhost" stands in for a blocked name: its address is refused at dial time
	// even though the caller used a different spelling (the IP).
	dl := net.Dialer{Control: DialControl(Options{Deny: []string{"localhost"}})}
	if c, err := dl.Dial("tcp", ln.Addr().String()); err == nil {
		c.Close()
		t.Fatal("dial to an address behind a blocked name succeeded")
	}
	ok := net.Dialer{Control: DialControl(Options{})}
	c, err := ok.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("unrelated dial refused: %v", err)
	}
	c.Close()
}

func TestCanonHostAndAllowEntries(t *testing.T) {
	for _, h := range []string{"a\u3002b", "a%2eb", "a b", "a\\b", "u@h", ""} {
		if _, err := CanonHost(h); err == nil {
			t.Errorf("CanonHost accepted %q", h)
		}
	}
	if h, err := CanonHost("Example.ORG."); err != nil || h != "example.org" {
		t.Errorf("got %q %v", h, err)
	}
	for _, e := range []string{"com", "*.example.org", ".example.org", "example.org:443", "", "http://x.org"} {
		if ValidAllowEntry(e) == nil {
			t.Errorf("allow entry %q accepted", e)
		}
	}
	for _, e := range []string{"example.org", "shop.example.org", "127.0.0.1", "localhost"} {
		if err := ValidAllowEntry(e); err != nil {
			t.Errorf("allow entry %q refused: %v", e, err)
		}
	}
}

func TestDialControlForLocalOnlyLoopback(t *testing.T) {
	d := Decision{Local: true, Host: "localhost:1"}
	f := DialControlFor(d, Options{})
	if err := f("tcp", "127.0.0.1:80", nil); err != nil {
		t.Errorf("loopback refused: %v", err)
	}
	if err := f("tcp", "[::1]:80", nil); err != nil {
		t.Errorf("ipv6 loopback refused: %v", err)
	}
	for _, a := range []string{"93.184.216.34:80", "10.0.0.5:80", "169.254.169.254:80", "[2001:db8::1]:80"} {
		if err := f("tcp", a, nil); err == nil {
			t.Errorf("local run connected to %s", a)
		}
	}
	// a remote decision is not restricted by this rule
	if err := DialControlFor(Decision{Local: false}, Options{})("tcp", "93.184.216.34:80", nil); err != nil {
		t.Errorf("remote run refused: %v", err)
	}
}
