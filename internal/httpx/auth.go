package httpx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// authState applies the test's credentials to requests. The OAuth2 token is
// cached and shared by every virtual user, fetched once and refreshed shortly
// before it expires.
type authState struct {
	a      spec.Auth
	header string // header the credential goes into

	mu      sync.Mutex
	token   string
	expires time.Time
	fetch   sync.Mutex // one token request at a time
}

// expandEnv replaces ${NAME} (and ${NAME:-default}) with the environment variable, so secrets can
// stay out of test files. An unset variable is an error, never an empty secret.
func expandEnv(s string) (string, error) {
	var missing []string
	out := os.Expand(s, func(k string) string {
		// ${NAME:-default}: the default is used when NAME is unset or empty.
		if name, def, hasDef := strings.Cut(k, ":-"); hasDef {
			if v, ok := os.LookupEnv(name); ok && v != "" {
				return v
			}
			return def
		}
		v, ok := os.LookupEnv(k)
		if !ok {
			missing = append(missing, k)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("environment variable %s is not set", strings.Join(missing, ", "))
	}
	return out, nil
}

func newAuth(a *spec.Auth) (*authState, error) {
	if a == nil {
		return nil, nil
	}
	c := *a
	var err error
	for _, f := range []*string{&c.Token, &c.User, &c.Password, &c.Header, &c.TokenURL, &c.ClientID, &c.Secret, &c.Scope} {
		if *f, err = expandEnv(*f); err != nil {
			return nil, fmt.Errorf("auth: %w", err)
		}
	}
	st := &authState{a: c, header: "Authorization"}
	need := func(ok bool, what string) error {
		if !ok {
			return fmt.Errorf("auth kind %q needs %s", c.Kind, what)
		}
		return nil
	}
	switch c.Kind {
	case "bearer":
		err = need(c.Token != "", "token")
	case "basic":
		err = need(c.User != "", "user")
	case "api_key":
		err = need(c.Token != "", "token")
		st.header = c.Header
		if st.header == "" {
			st.header = "X-API-Key"
		}
	case "oauth2_client_credentials":
		if err = need(c.TokenURL != "" && c.ClientID != "" && c.Secret != "", "token_url, client_id and client_secret"); err == nil {
			var u *url.URL
			if u, err = url.Parse(c.TokenURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				err = errors.New("auth: token_url must be an http(s) URL")
			}
		}
	default:
		err = fmt.Errorf("auth kind %q is not supported (use bearer, basic, api_key or oauth2_client_credentials)", c.Kind)
	}
	if err != nil {
		return nil, err
	}
	return st, nil
}

// secrets lists every literal that must never appear in an error message.
func (s *authState) secrets() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	tok := s.token
	s.mu.Unlock()
	out := []string{s.a.Token, s.a.Password, s.a.Secret, tok}
	if s.a.Kind == "basic" {
		out = append(out, base64.StdEncoding.EncodeToString([]byte(s.a.User+":"+s.a.Password)))
	}
	return out
}

// apply sets the credential on req. A header the step set itself wins.
func (t *Transport) applyAuth(ctx context.Context, req *http.Request) (used string, err error) {
	s := t.auth
	if s == nil || req.Header.Get(s.header) != "" {
		return "", nil
	}
	switch s.a.Kind {
	case "bearer":
		req.Header.Set(s.header, "Bearer "+s.a.Token)
	case "basic":
		req.SetBasicAuth(s.a.User, s.a.Password)
	case "api_key":
		req.Header.Set(s.header, s.a.Token)
	case "oauth2_client_credentials":
		tok, err := t.oauthToken(ctx, "")
		if err != nil {
			return "", err
		}
		req.Header.Set(s.header, "Bearer "+tok)
		return tok, nil
	}
	return "", nil
}

// oauthToken returns the cached token, fetching a new one when none exists,
// it is about to expire, or stale names the token the server just
// rejected.
func (t *Transport) oauthToken(ctx context.Context, stale string) (string, error) {
	s := t.auth
	s.mu.Lock()
	if s.token != "" && s.token != stale && time.Now().Before(s.expires) {
		tok := s.token
		s.mu.Unlock()
		return tok, nil
	}
	s.mu.Unlock()
	s.fetch.Lock()
	defer s.fetch.Unlock()
	s.mu.Lock() // another VU may have refreshed while we waited
	if s.token != "" && s.token != stale && time.Now().Before(s.expires) {
		tok := s.token
		s.mu.Unlock()
		return tok, nil
	}
	s.mu.Unlock()

	u, _ := url.Parse(s.a.TokenURL)
	if !t.allowedHost(u.Host) {
		t.refused.Add(1)
		t.onRefuse()
		return "", errors.New("oauth2: token_url host is not allowed")
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if s.a.Scope != "" {
		form.Set("scope", s.a.Scope)
	}
	rctx, cancel := context.WithTimeout(ctx, t.opt.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, s.a.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("oauth2: bad token_url")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(s.a.ClientID), url.QueryEscape(s.a.Secret))
	// No redirects for the token request: credentials must not follow a 3xx.
	c := &http.Client{Transport: t.rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		_, msg := classify(err)
		return "", fmt.Errorf("oauth2 token request failed: %s", t.scrub(msg))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 200 {
		// The body is not echoed: error pages can quote the credentials.
		return "", fmt.Errorf("oauth2 token request answered status %d", resp.StatusCode)
	}
	var tr struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.Number     `json:"expires_in"`
		TokenType   string          `json:"token_type"`
		Extra       json.RawMessage `json:"-"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", errors.New("oauth2 token response has no access_token")
	}
	life := 3600 * time.Second
	if n, err := tr.ExpiresIn.Float64(); err == nil && n > 0 {
		life = time.Duration(n * float64(time.Second))
	}
	s.mu.Lock()
	margin := life / 10 // refresh a little early, at most 30s
	if margin > 30*time.Second {
		margin = 30 * time.Second
	}
	s.token, s.expires = tr.AccessToken, time.Now().Add(life-margin)
	s.mu.Unlock()
	return tr.AccessToken, nil
}

// scrub removes every known secret from a message, then applies the generic
// pattern redaction.
func (t *Transport) scrub(msg string) string {
	for _, sec := range t.Secrets() {
		if len(sec) >= 4 {
			msg = strings.ReplaceAll(msg, sec, safety.Redacted)
		}
	}
	return safety.RedactText(msg)
}

// AuthorizeRequest adds the test's credentials to req (for example the
// WebSocket handshake). It does nothing when no auth is configured or the
// request already carries the credential header.
func (t *Transport) AuthorizeRequest(ctx context.Context, req *http.Request) error {
	_, err := t.applyAuth(ctx, req)
	return err
}

// Secrets lists the literals that must never appear in a message.
func (t *Transport) Secrets() []string {
	return append(t.auth.secrets(), t.opt.ExtraSecrets...)
}
