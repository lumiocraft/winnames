// Package ai is the optional assist layer of the check module. It can only do
// three things: order the checks the user already allowed, explain findings in
// plain words, and write a short summary. It never chooses a target, never
// sends a request to the target, never runs a command and never changes a
// severity. The tool works the same, only less chatty, with no key at all.
//
// Providers are free-tier, bring-your-own-key: Gemini, Groq and OpenRouter
// (all speak the OpenAI chat-completions format). Keys come from the
// environment, never from a file in the repository.
package ai

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Request is one model call. Text only, no tools, no function calling.
type Request struct {
	System    string
	User      string
	MaxTokens int
}

// Response is the model's text and the token counts the provider reported.
type Response struct {
	Text      string
	Provider  string
	Model     string
	InTokens  int
	OutTokens int
}

// Provider is one model endpoint.
type Provider interface {
	Name() string
	Complete(ctx context.Context, r Request) (Response, error)
}

// LimitError means the provider answered 429 or said its quota is used up.
type LimitError struct {
	Provider   string
	RetryAfter time.Duration // zero when the provider gave no hint
	Daily      bool          // true when the daily quota is gone, so wait for the reset
}

func (e *LimitError) Error() string {
	kind := "rate limit"
	if e.Daily {
		kind = "daily quota"
	}
	return fmt.Sprintf("%s: %s reached (retry after %s)", e.Provider, kind, e.RetryAfter)
}

// Sentinel errors. All error text passes through Redact before it is shown.
var (
	ErrAuth         = errors.New("provider rejected the key")
	ErrUnavailable  = errors.New("provider unavailable")
	ErrAllExhausted = errors.New("no AI provider available; using the offline fallback")
	ErrBadOutput    = errors.New("model output rejected by validation")
)
