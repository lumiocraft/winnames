package spec

import "fmt"

const redacted = "[redacted]"

func hide(s string) string {
	if s == "" {
		return ""
	}
	return redacted
}

// Redacted returns a copy of a with every secret replaced, safe to log or print.
func (a Auth) Redacted() Auth {
	a.Token, a.Password, a.Secret = hide(a.Token), hide(a.Password), hide(a.Secret)
	return a
}

// String and GoString keep secrets out of %v, %+v and %#v output.
func (a Auth) String() string {
	r := a.Redacted()
	return fmt.Sprintf("auth{kind:%s user:%s header:%s token_url:%s client_id:%s scope:%s token:%s password:%s client_secret:%s}",
		r.Kind, r.User, r.Header, r.TokenURL, r.ClientID, r.Scope, r.Token, r.Password, r.Secret)
}

func (a Auth) GoString() string { return a.String() }

// LiteralSecretFields names the secret fields (token, password, client_secret)
// that hold a real value instead of a ${NAME} placeholder. A spec with any of
// them must not be sent to another machine.
func (a Auth) LiteralSecretFields() []string {
	var out []string
	for _, f := range []struct{ name, v string }{{"token", a.Token}, {"password", a.Password}, {"client_secret", a.Secret}} {
		if f.v != "" && !placeholderOnly(f.v) {
			out = append(out, f.name)
		}
	}
	return out
}

// placeholderOnly reports whether s is exactly one ${NAME} reference.
func placeholderOnly(s string) bool {
	if len(s) < 4 || s[:2] != "${" || s[len(s)-1] != '}' {
		return false
	}
	for _, r := range s[2 : len(s)-1] {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
