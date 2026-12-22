package decisioncontext

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// AdapterInput is the sanitized, wire-ready payload passed to a model adapter.
type AdapterInput struct {
	State     string    `json:"state"`
	Questions Questions `json:"questions"`
	Model     string    `json:"model,omitempty"`
}

// AdapterOutput is the normalized response returned by a model adapter.
type AdapterOutput struct {
	Model      string               `json:"model"`
	Calibrated bool                 `json:"calibrated"`
	Answers    map[string]RawAnswer `json:"answers"`
	Usage      *Usage               `json:"usage,omitempty"`
}

// Adapter executes a decision batch against a model backend.
type Adapter interface {
	Decide(context.Context, AdapterInput) (AdapterOutput, error)
}

// AdapterFunc adapts a function into an Adapter.
type AdapterFunc func(context.Context, AdapterInput) (AdapterOutput, error)

// Decide invokes the AdapterFunc with default retry settings.
func (f AdapterFunc) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	return DefineAdapter(f).Decide(ctx, in)
}

// DefineAdapter wraps fn with input validation, control-character sanitization,
// local threshold stripping, retries on retryable errors, and output validation.
func DefineAdapter(fn AdapterFunc, opts ...RetryConfig) Adapter {
	var retry RetryConfig
	if len(opts) > 0 {
		retry = opts[0]
	}
	return retryingAdapter{fn: fn, retry: retry}
}

type retryingAdapter struct {
	fn    AdapterFunc
	retry RetryConfig
}

func (a retryingAdapter) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	maxWait := a.retry.maxRetryAfter()
	return runCheckedAdapter(ctx, in, func(ctx context.Context, prepared AdapterInput) (AdapterOutput, error) {
		return executeWithRetry(ctx, a.retry, func() (AdapterOutput, retryAttemptResult) {
			callIn := AdapterInput{State: prepared.State, Questions: cloneQuestions(prepared.Questions), Model: prepared.Model}
			res, err := a.fn(ctx, callIn)
			if err == nil {
				return res, retryAttemptResult{}
			}
			attempt := retryAttemptResult{err: err, retryable: retryableAdapterError(err)}
			var adapterErr *AdapterError
			if errors.As(err, &adapterErr) && adapterErr.RetryAfter > 0 && adapterErr.RetryAfter <= maxWait {
				attempt.retryAfter, attempt.hasRetryAfter = adapterErr.RetryAfter, true
			}
			return res, attempt
		})
	})
}

type checkedAdapterFunc func(context.Context, AdapterInput) (AdapterOutput, error)

func (f checkedAdapterFunc) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	return runCheckedAdapter(ctx, in, f)
}

func runCheckedAdapter(ctx context.Context, in AdapterInput, fn func(context.Context, AdapterInput) (AdapterOutput, error)) (AdapterOutput, error) {
	if err := ctx.Err(); err != nil {
		return AdapterOutput{}, err
	}
	prepared, err := prepareAdapterInput(in)
	if err != nil {
		return AdapterOutput{}, err
	}
	out, err := fn(ctx, prepared)
	if ctx.Err() != nil {
		return AdapterOutput{}, ctx.Err()
	}
	if err != nil {
		return out, err
	}
	if err := verifyAdapterOutput(in.Questions, out); err != nil {
		return out, err
	}
	return out, nil
}

func prepareAdapterInput(in AdapterInput) (AdapterInput, error) {
	if len(in.Questions) < 1 || len(in.Questions) > 100 {
		return AdapterInput{}, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	qs := make(Questions, len(in.Questions))
	for name, q := range in.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return AdapterInput{}, invalid("invalid_questions", "invalid question "+name)
		}
		qs[name] = wireQuestion(q)
	}
	return AdapterInput{State: sanitizeText(in.State), Questions: qs, Model: in.Model}, nil
}

func retryableAdapterError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var adapterErr *AdapterError
	if errors.As(err, &adapterErr) {
		return retryableStatus(adapterErr.StatusCode)
	}
	var status interface{ StatusCode() int }
	if errors.As(err, &status) {
		return retryableStatus(status.StatusCode())
	}
	var retry interface{ Retryable() bool }
	return errors.As(err, &retry) && retry.Retryable()
}

func verifyAdapterOutput(qs Questions, out AdapterOutput) error {
	for key, q := range qs {
		if answer, ok := out.Answers[key]; !ok || !validAnswer(q, answer) {
			return fmt.Errorf("adapter protocol: missing or invalid answer for %q", key)
		}
	}
	return nil
}

func isProbability(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

func validAnswer(q Question, a RawAnswer) bool {
	if a.Type == "refusal" {
		return true
	}
	if a.Type != q.Type {
		return false
	}
	if a.Type == "noul" {
		return isProbability(a.Noul)
	}
	if !isProbability(a.Confidence) || len(a.Probabilities) == 0 {
		return false
	}
	for _, prob := range a.Probabilities {
		if !isProbability(prob) {
			return false
		}
	}
	criteria, _ := q.criteria()
	switch options := criteria.(type) {
	case []string:
		return a.Score >= 0 && a.Score <= float64(len(options)-1) && allScoreIndexes(a.Probabilities, len(options))
	case map[string]*string:
		return validChoice(options, a.Choice, a.Probabilities)
	default:
		return false
	}
}

func validChoice(options map[string]*string, choice string, probs map[string]float64) bool {
	if _, ok := options[choice]; !ok {
		return false
	}
	for key := range probs {
		if _, ok := options[key]; !ok {
			return false
		}
	}
	return true
}

func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 32 && r != '\t' && r != '\n' && r != '\r') ||
			(r >= 127 && r <= 159) || (r >= 0xfdd0 && r <= 0xfdef) ||
			r == 0xfffe || r == 0xffff {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}
