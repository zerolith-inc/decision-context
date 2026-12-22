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

type checkedAdapterFunc func(context.Context, AdapterInput) (AdapterOutput, error)

func prepareAdapterInput(in AdapterInput) (AdapterInput, error) {
	if len(in.Questions) < 1 || len(in.Questions) > 100 {
		return AdapterInput{}, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	qs := make(Questions, len(in.Questions))
	for name, q := range in.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return AdapterInput{}, invalid("invalid_questions", "invalid question "+name)
		}
		qs[name] = wire(q)
	}
	return AdapterInput{State: sanitize(in.State), Questions: qs, Model: in.Model}, nil
}

func cloneQuestions(qs Questions) Questions {
	out := make(Questions, len(qs))
	for k, v := range qs {
		out[k] = v
	}
	return out
}

func (f checkedAdapterFunc) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	if err := ctx.Err(); err != nil {
		return AdapterOutput{}, err
	}
	input, err := prepareAdapterInput(in)
	if err != nil {
		return AdapterOutput{}, err
	}
	out, err := f(ctx, input)
	if ctx.Err() != nil {
		return AdapterOutput{}, ctx.Err()
	}
	if err != nil {
		return out, err
	}
	return out, verify(in.Questions, out)
}

func (f AdapterFunc) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	if err := ctx.Err(); err != nil {
		return AdapterOutput{}, err
	}
	input, err := prepareAdapterInput(in)
	if err != nil {
		return AdapterOutput{}, err
	}
	for attempt := 0; ; attempt++ {
		callInput := AdapterInput{
			State:     input.State,
			Questions: cloneQuestions(input.Questions),
			Model:     input.Model,
		}
		out, err := f(ctx, callInput)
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
		if !ok || !validAnswer(q, a) {
			return fmt.Errorf("adapter protocol: missing or invalid answer for %q", k)
		}
	}
	return nil
}
func probability(v float64) bool { return v >= 0 && v <= 1 }

func validAnswer(q Question, a RawAnswer) bool {
	if a.Type == "refusal" {
		return true
	}
	if a.Type != q.Type {
		return false
	}
	if a.Type == "noul" {
		return probability(a.Noul)
	}
	if !probability(a.Confidence) || len(a.Probabilities) == 0 {
		return false
	}
	for _, v := range a.Probabilities {
		if !probability(v) {
			return false
		}
	}
	criteria, _ := q.criteria()
	switch options := criteria.(type) {
	case []string:
		return a.Score >= 0 && a.Score <= float64(len(options)-1) && allScoreIndexes(a.Probabilities, len(options))
	case map[string]*string:
		return validChoice(options, a.Choice, a.Probabilities)
	}
	return false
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
