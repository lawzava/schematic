package llm

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrUsageLimit matches (errors.Is) a *UsageLimitError: the user's plan
	// or quota is exhausted. Show it; never fall back to another provider or
	// billing path (docs/stack.md section 4).
	ErrUsageLimit = errors.New("llm: usage limit reached")

	// ErrIncomplete means a stream ended without its terminal event, or the
	// model reported an incomplete or failed response.
	ErrIncomplete = errors.New("llm: response did not complete")

	// ErrSecretInRequest means a Guard found a secret value in a request. No
	// network call was made.
	ErrSecretInRequest = errors.New("llm: request contains a secret value")

	// ErrUnsupported means the request needs something the provider cannot
	// do.
	ErrUnsupported = errors.New("llm: unsupported by this provider")
)

func errUnsupported(what string) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, what)
}

// NewAPIError builds an APIError with every field redacted against secrets
// before it is stored, so no rendering of it (Error, fmt verbs, JSON, logs)
// can expose a credential that a server echoed back.
func NewAPIError(status int, code, typ, param, message, requestID string, secrets ...Secret) *APIError {
	return &APIError{
		Status:    status,
		Code:      Redact(code, secrets...),
		Type:      Redact(typ, secrets...),
		Param:     Redact(param, secrets...),
		Message:   Redact(message, secrets...),
		RequestID: Redact(requestID, secrets...),
	}
}

// NewUsageLimitError builds a UsageLimitError with every field redacted
// against secrets.
func NewUsageLimitError(code, message, requestID string, secrets ...Secret) *UsageLimitError {
	return &UsageLimitError{
		Code:      Redact(code, secrets...),
		Message:   Redact(message, secrets...),
		RequestID: Redact(requestID, secrets...),
	}
}

// NewIncompleteError returns an error wrapping ErrIncomplete whose detail
// text is redacted against secrets. The detail joins the non-empty parts with
// ": " (a provider's code and message); with none it is ErrIncomplete alone.
func NewIncompleteError(detail string, secrets ...Secret) error {
	if detail = strings.TrimSpace(detail); detail == "" {
		return fmt.Errorf("%w", ErrIncomplete)
	}
	return fmt.Errorf("%w: %s", ErrIncomplete, Redact(detail, secrets...))
}

// JoinDetail joins the non-empty parts of a provider's error with ": ", so a
// failure with an empty code or message never reads ": :".
func JoinDetail(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ": ")
}

// IncompleteMessage words an ErrIncomplete for a person: that the answer did
// not complete, the provider's reason when it gave one, and what to do.
func IncompleteMessage(err error) string {
	detail := ""
	if s := err.Error(); strings.Contains(s, ErrIncomplete.Error()) {
		_, rest, _ := strings.Cut(s, ErrIncomplete.Error())
		detail = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	}
	msg := "The model's response did not complete"
	if detail != "" {
		msg += " (" + detail + ")"
	}
	return msg + ". Send the prompt again."
}

// IsUsageLimitCode reports whether a provider error code means the user's
// plan or quota is exhausted (as opposed to a transient rate limit).
func IsUsageLimitCode(code string) bool {
	switch code {
	case "subscription_sharing_usage_limit_exceeded", "insufficient_quota":
		return true
	}
	return false
}

// UsageLimitError is a usage-limit rejection from a provider. It carries only
// what a UI may show.
type UsageLimitError struct {
	// Code is the provider's machine-readable code, when it gave one.
	Code string
	// Message is the provider's text, with credentials removed.
	Message string
	// RequestID is the provider's request ID, for support.
	RequestID string
}

func (e *UsageLimitError) Error() string {
	s := ErrUsageLimit.Error()
	if e.Code != "" {
		s += " (" + e.Code + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// Is makes errors.Is(err, ErrUsageLimit) true.
func (e *UsageLimitError) Is(target error) bool { return target == ErrUsageLimit }

// APIError is a non-success answer from a provider, with credentials removed
// from its text.
type APIError struct {
	Status    int
	Code      string
	Type      string
	Param     string
	Message   string
	RequestID string
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("llm: provider error: status %d", e.Status)
	if e.Code != "" {
		s += " code " + e.Code
	} else if e.Type != "" {
		s += " type " + e.Type
	}
	if e.Param != "" {
		s += " param " + e.Param
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.RequestID != "" {
		s += " (request " + e.RequestID + ")"
	}
	return s
}
