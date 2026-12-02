package ai

import (
	"errors"
	"net/url"

	"bytes"
	"context"
	"encoding/json"
	"github.com/lumiocraft/classload/internal/safety"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Known free-tier endpoints, all OpenAI chat-completions compatible. Verified
// in the providers' docs (see docs/check.md). The base URL is fixed per
// provider: the client never talks to any other host and never follows redirects.
const (
	GeminiBase     = "https://generativelanguage.googleapis.com/v1beta/openai"
	GroqBase       = "https://api.groq.com/openai/v1"
	OpenRouterBase = "https://openrouter.ai/api/v1"
)

// Compat is a chat-completions client for one provider.
type Compat struct {
	ProviderName string
	Base         string // one of the constants above, or an httptest URL in tests
	Key          string
	Model        string
	HTTP         *http.Client // nil means a client with a 30 s timeout and no redirects
}

func (c *Compat) Name() string { return c.ProviderName }

func (c *Compat) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type chatReq struct {
	Model       string    `json:"model"`
	Messages    []chatMsg `json:"messages"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature float64   `json:"temperature"`
}
type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type chatResp struct {
	Choices []struct {
		Message chatMsg `json:"message"`
	} `json:"choices"`
	Usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Validate refuses a provider that could send the key somewhere unexpected or
// spend money. The base URL must be one of the three fixed endpoints (or a
// loopback URL, for tests), over https for the real ones, and an OpenRouter
// model must be a ":free" model, because any other model is billed.
func (c *Compat) Validate() error {
	base := strings.TrimRight(c.Base, "/")
	switch base {
	case GeminiBase, GroqBase:
		return nil
	case OpenRouterBase:
		if !strings.HasSuffix(c.Model, ":free") {
			return errors.New("openrouter model " + strconv.Quote(c.Model) + " is not a :free model, and other models cost money")
		}
		return nil
	}
	u, err := url.Parse(base)
	if err == nil && u.Scheme == "http" && safety.IsLocal(strings.ToLower(u.Hostname())) {
		return nil
	}
	return errors.New("provider base URL is not one of the fixed endpoints; the key will not be sent")
}

// Complete sends one request. Temperature is 0 so results are as repeatable as the provider allows.
func (c *Compat) Complete(ctx context.Context, r Request) (Response, error) {
	if c.Key == "" {
		return Response{}, ErrAuth
	}
	if err := c.Validate(); err != nil {
		return Response{}, wrapNet(err.Error())
	}
	body, _ := json.Marshal(chatReq{Model: c.Model, MaxTokens: r.MaxTokens, Temperature: 0,
		Messages: []chatMsg{{"system", r.System}, {"user", r.User}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Base, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return Response{}, wrapNet(Redact(err.Error(), c.Key))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return Response{}, limitFrom(c.ProviderName, resp.Header, string(raw))
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return Response{}, ErrAuth
	case resp.StatusCode >= 500 || resp.StatusCode == 408:
		return Response{}, ErrUnavailable
	case resp.StatusCode != 200:
		return Response{}, wrapNet("HTTP " + strconv.Itoa(resp.StatusCode))
	}
	var out chatResp
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return Response{}, ErrBadOutput
	}
	return Response{Text: out.Choices[0].Message.Content, Provider: c.ProviderName, Model: c.Model,
		InTokens: out.Usage.Prompt, OutTokens: out.Usage.Completion}, nil
}

type netErr string

func (e netErr) Error() string { return "provider error: " + string(e) }
func (e netErr) Unwrap() error { return ErrUnavailable }
func wrapNet(s string) error   { return netErr(s) }

// limitFrom reads Retry-After (seconds), Groq's x-ratelimit-reset-* hints and
// "per day" wording to tell a short rate limit from a spent daily quota.
func limitFrom(name string, h http.Header, body string) *LimitError {
	le := &LimitError{Provider: name}
	if v := h.Get("Retry-After"); v != "" {
		if s, err := strconv.ParseFloat(v, 64); err == nil {
			le.RetryAfter = time.Duration(s * float64(time.Second))
		}
	}
	low := strings.ToLower(body)
	if strings.Contains(low, "per day") || strings.Contains(low, "daily") || strings.Contains(low, "free-models-per-day") || le.RetryAfter > time.Hour {
		le.Daily = true
	}
	return le
}
