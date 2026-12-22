package decisioncontext

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v5"
)

const (
	defaultMaxRetries     = 2
	defaultBackoffInitial = 500 * time.Millisecond
	defaultBackoffMax     = 5 * time.Second
	defaultBackoffJitter  = 0.25
	defaultMaxRetryAfter  = 60 * time.Second
)

// RetryConfig configures retry counts, exponential backoff, jitter, and
// Retry-After clamping for model adapters.
type RetryConfig struct {
	MaxRetries     *int
	BackoffInitial time.Duration
	BackoffMax     time.Duration
	BackoffJitter  *float64
	MaxRetryAfter  time.Duration
}

func (c RetryConfig) maxRetries() int {
	if c.MaxRetries != nil {
		return max(0, *c.MaxRetries)
	}
	return defaultMaxRetries
}

func (c RetryConfig) backoffInitial() time.Duration {
	if c.BackoffInitial > 0 {
		return c.BackoffInitial
	}
	return defaultBackoffInitial
}

func (c RetryConfig) backoffMax() time.Duration {
	if c.BackoffMax > 0 {
		return c.BackoffMax
	}
	return defaultBackoffMax
}

func (c RetryConfig) backoffJitter() float64 {
	if c.BackoffJitter != nil {
		return min(1, max(0, *c.BackoffJitter))
	}
	return defaultBackoffJitter
}

func (c RetryConfig) maxRetryAfter() time.Duration {
	if c.MaxRetryAfter > 0 {
		return c.MaxRetryAfter
	}
	return defaultMaxRetryAfter
}

func retryableStatus(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		(status >= 500 && status <= 599)
}

func parseRetryAfter(h http.Header, maxWait time.Duration) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}

	if rawMs := strings.TrimSpace(h.Get("Retry-After-Ms")); rawMs != "" {
		if ms, err := strconv.ParseFloat(rawMs, 64); err == nil && !math.IsNaN(ms) && !math.IsInf(ms, 0) && ms >= 0 {
			d := time.Duration(ms * float64(time.Millisecond))
			if d <= maxWait {
				return d, true
			}
		}
	}

	if raw := strings.TrimSpace(h.Get("Retry-After")); raw != "" {
		if seconds, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) && seconds >= 0 {
			d := time.Duration(seconds * float64(time.Second))
			if d <= maxWait {
				return d, true
			}
			return 0, false
		}
		if date, err := http.ParseTime(raw); err == nil {
			d := time.Until(date)
			if d >= 0 && d <= maxWait {
				return d, true
			}
		}
	}

	return 0, false
}

type retryAttemptResult struct {
	err           error
	retryable     bool
	retryAfter    time.Duration
	hasRetryAfter bool
}

func executeWithRetry[T any](ctx context.Context, cfg RetryConfig, fn func() (T, retryAttemptResult)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	exp := backoff.NewExponentialBackOff()
	exp.InitialInterval = cfg.backoffInitial()
	exp.MaxInterval = cfg.backoffMax()
	exp.RandomizationFactor = cfg.backoffJitter()
	exp.Multiplier = 2

	var lastErr error
	maxTries := uint(cfg.maxRetries() + 1)

	result, err := backoff.Retry(
		ctx,
		func() (T, error) {
			val, attempt := fn()
			if attempt.err == nil {
				lastErr = nil
				return val, nil
			}
			lastErr = attempt.err
			if ctx.Err() != nil {
				return zero, backoff.Permanent(ctx.Err())
			}
			if !attempt.retryable {
				return zero, backoff.Permanent(attempt.err)
			}
			if attempt.hasRetryAfter {
				return zero, &backoff.RetryAfterError{Duration: attempt.retryAfter}
			}
			return zero, attempt.err
		},
		backoff.WithBackOff(exp),
		backoff.WithMaxTries(maxTries),
		backoff.WithMaxElapsedTime(0),
	)
	if err == nil {
		return result, nil
	}
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}

	// cenkalti/backoff/v5 checks numTries >= MaxTries before unwrapping PermanentError.
	var perm *backoff.PermanentError
	if errors.As(err, &perm) {
		return zero, perm.Err
	}
	var retryAfter *backoff.RetryAfterError
	if errors.As(err, &retryAfter) && lastErr != nil {
		return zero, lastErr
	}
	if lastErr != nil && errors.Is(err, lastErr) {
		return zero, err
	}
	return zero, err
}
