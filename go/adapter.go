package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type AdapterInput struct {
	State     string    `json:"state"`
	Questions Questions `json:"questions"`
	Model     string    `json:"model,omitempty"`
}
type Usage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
}
type AdapterOutput struct {
	Model      string               `json:"model"`
	Calibrated bool                 `json:"calibrated"`
	Answers    map[string]RawAnswer `json:"answers"`
	Usage      *Usage               `json:"usage,omitempty"`
}
type Adapter interface {
	Decide(context.Context, AdapterInput) (AdapterOutput, error)
}
type AdapterFunc func(context.Context, AdapterInput) (AdapterOutput, error)

// DefineAdapter retries errors implementing StatusCode() int (408, 429, 5xx)
// or Retryable() bool up to twice, respecting caller cancellation.
func DefineAdapter(f AdapterFunc) Adapter { return f }
func (f AdapterFunc) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	if err := ctx.Err(); err != nil {
		return AdapterOutput{}, err
	}
	if len(in.Questions) < 1 || len(in.Questions) > 100 {
		return AdapterOutput{}, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	qs := Questions{}
	for name, q := range in.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return AdapterOutput{}, invalid("invalid_questions", "invalid question "+name)
		}
		qs[name] = wire(q)
	}
	input := AdapterInput{sanitize(in.State), qs, in.Model}
	for attempt := 0; ; attempt++ {
		out, err := f(ctx, input)
		if ctx.Err() != nil {
			return AdapterOutput{}, ctx.Err()
		}
		if err == nil {
			return out, verify(in.Questions, out)
		}
		if attempt >= 2 || !retryableAdapterError(err) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return AdapterOutput{}, ctx.Err()
		case <-time.After(retryDelay(nil, attempt)):
		}
	}
}

func retryableAdapterError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var status interface{ StatusCode() int }
	if errors.As(err, &status) {
		return retryableStatus(status.StatusCode())
	}
	var retry interface{ Retryable() bool }
	return errors.As(err, &retry) && retry.Retryable()
}

func verify(qs Questions, out AdapterOutput) error {
	for k, q := range qs {
		a, ok := out.Answers[k]
		if !ok || a.Type != q.Type && a.Type != "refusal" {
			return fmt.Errorf("adapter protocol: missing or invalid answer for %q", k)
		}
	}
	return nil
}
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 && r != '\t' && r != '\n' && r != '\r' || r >= 127 && r <= 159 || r >= 0xfdd0 && r <= 0xfdef || r == 0xfffe || r == 0xffff {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
}
func wire(q Question) Question {
	q.Thresholds = nil
	if q.Instructions != nil {
		s := sanitize(*q.Instructions)
		q.Instructions = &s
	}
	criteria, _ := q.criteria()
	switch v := criteria.(type) {
	case []string:
		for i, s := range v {
			v[i] = sanitize(s)
		}
	case map[string]*string:
		for k, s := range v {
			if s != nil {
				x := sanitize(*s)
				v[k] = &x
			}
		}
	}
	q.Criteria, _ = json.Marshal(criteria)
	return q
}
