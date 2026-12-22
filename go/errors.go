package decisioncontext

import (
	"fmt"
	"strings"
	"time"
)

// Error is a structured error with a machine-readable Code.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func invalid(code, msg string) error {
	return &Error{Code: code, Err: fmt.Errorf("%s", msg)}
}

// AdapterError represents a non-2xx HTTP response or upstream envelope error
// returned by a model adapter.
type AdapterError struct {
	StatusCode int
	Body       string
	RetryAfter time.Duration
}

func (e *AdapterError) Error() string {
	detail := extractErrorDetail(e.Body)
	if detail == "" {
		return fmt.Sprintf("HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, detail)
}

func (e *AdapterError) Retryable() bool {
	return retryableStatus(e.StatusCode)
}

func joinErrorMessages(messages []string, fallback string) string {
	var clean []string
	for _, msg := range messages {
		if trimmed := strings.TrimSpace(msg); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return fallback
	}
	return strings.Join(clean, "; ")
}
