package ai

import (
	"regexp"
	"strings"
)

var keyShapes = regexp.MustCompile(`(sk-or-v1-[A-Za-z0-9_\-]{8,}|sk-[A-Za-z0-9_\-]{16,}|AIza[0-9A-Za-z_\-]{20,}|gsk_[A-Za-z0-9]{16,}|Bearer\s+[A-Za-z0-9._\-]{12,})`)

// Redact removes API keys from any text that may be logged, shown or written
// to a report. It removes the exact values of the configured keys and anything
// shaped like a known provider key.
func Redact(s string, keys ...string) string {
	for _, k := range keys {
		if len(k) >= 8 {
			s = strings.ReplaceAll(s, k, "[redacted-key]")
		}
	}
	return keyShapes.ReplaceAllString(s, "[redacted-key]")
}
