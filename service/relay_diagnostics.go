package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

// Diagnostics retain bounded provider categories, never raw messages, URLs,
// private state IDs or request content. A digest correlates suppressed details.
type RelayDiagnostic struct {
	Origin          string `json:"origin"`
	Code            string `json:"code"`
	Type            string `json:"type"`
	Event           string `json:"event,omitempty"`
	MessageClass    string `json:"message_class,omitempty"`
	Fingerprint     string `json:"fingerprint,omitempty"`
	DetailsRedacted bool   `json:"details_redacted,omitempty"`
	Cancellation    string `json:"cancellation,omitempty"`
}

var diagnosticSymbol = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9_.:-]{0,95}|[0-9]{1,6})$`)
var diagnosticOpaque = regexp.MustCompile(`[a-zA-Z0-9]{32,}`)

func DiagnosticCategory(value string) string {
	if value == "" {
		return "not_provided"
	}
	lower := strings.ToLower(value)
	if !diagnosticSymbol.MatchString(value) || diagnosticOpaque.MatchString(value) ||
		strings.HasPrefix(lower, "sk-") || strings.HasPrefix(lower, "sess_") || strings.HasPrefix(lower, "resp_") ||
		strings.HasPrefix(lower, "call_") || strings.HasPrefix(lower, "enc_") || strings.HasPrefix(lower, "eyj") {
		return "redacted"
	}
	return value
}

func NewRelayDiagnostic(code, kind, message, event string) *RelayDiagnostic {
	d := &RelayDiagnostic{Origin: "upstream", Code: DiagnosticCategory(code), Type: DiagnosticCategory(kind)}
	if event != "" {
		d.Event = DiagnosticCategory(event)
	}
	d.DetailsRedacted = d.Code == "redacted" || d.Type == "redacted" || d.Event == "redacted" || message != ""
	if code != "" || kind != "" || message != "" {
		// Bounded hashing also avoids retaining a provider's arbitrarily large error.
		sum := sha256.Sum256([]byte(code[:min(len(code), 256)] + "\x00" + kind[:min(len(kind), 256)] + "\x00" + message[:min(len(message), 4096)]))
		d.Fingerprint = fmt.Sprintf("%x", sum[:12])
	}
	if message != "" {
		text := strings.ToLower(message[:min(len(message), 4096)])
		d.MessageClass = "unclassified_upstream_error"
		switch {
		case strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests"):
			d.MessageClass = "upstream_rate_limit"
		case strings.Contains(text, "quota") || strings.Contains(text, "insufficient balance"):
			d.MessageClass = "upstream_quota"
		case strings.Contains(text, "timed out") || strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded"):
			d.MessageClass = "upstream_timeout"
		case strings.Contains(text, "overload") || strings.Contains(text, "temporarily unavailable"):
			d.MessageClass = "upstream_unavailable"
		case strings.Contains(text, "invalid api key") || strings.Contains(text, "unauthorized"):
			d.MessageClass = "upstream_authentication"
		case strings.Contains(text, "context length") || strings.Contains(text, "context window"):
			d.MessageClass = "upstream_context_limit"
		}
	}
	return d
}

// A child attempt cancelled by the scheduler is not a downstream disconnect.
func RelayCancellationSource(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	cause := context.Cause(c.Request.Context())
	if errors.Is(cause, errSchedulerFirstEventTimeout) {
		return "scheduler_wait_timeout"
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return "request_deadline"
	}
	if errors.Is(cause, context.Canceled) {
		return "downstream_context_canceled"
	}
	return ""
}
