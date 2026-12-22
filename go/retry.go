package decisioncontext

import (
	"context"
	"errors"
	"math/rand/v2"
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

// boundedBackOff wraps backoff.ExponentialBackOff to cap InitialInterval at
// BackoffMax, apply downward-only bounded jitter [d*(1-jitter), d], and ignore
// Reset calls so Retry-After responses do not reset the exponential counter.
type boundedBackOff struct {
	exp       *backoff.ExponentialBackOff
	jitter    float64
	randFloat func() float64
}

func newRetryBackOff(cfg RetryConfig) *boundedBackOff {
	maxWait := cfg.backoffMax()
	exp := backoff.NewExponentialBackOff()
	exp.InitialInterval = min(cfg.backoffInitial(), maxWait)
	exp.MaxInterval = maxWait
	exp.RandomizationFactor = 0
	exp.Multiplier = 2
	return &boundedBackOff{
		exp:       exp,
		jitter:    cfg.backoffJitter(),
		randFloat: rand.Float64,
	}
}

func (b *boundedBackOff) Reset() {}

func (b *boundedBackOff) NextBackOff() time.Duration {
	d := b.exp.NextBackOff()
	if d == backoff.Stop {
		return d
	}
	if d > b.exp.MaxInterval {
		d = b.exp.MaxInterval
	}
	if b.jitter == 0 {
		return d
	}
	factor := 1 - b.jitter*b.randFloat()
	next := time.Duration(float64(d) * factor)
	return min(d, max(0, next))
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

	bo := newRetryBackOff(cfg)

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
		backoff.WithBackOff(bo),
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
