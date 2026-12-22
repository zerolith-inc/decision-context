package decisioncontext

import (
	"errors"
	"slices"
	"strings"
	"time"
)

func normalizeEngineAdapter(a Adapter) Adapter {
	switch a.(type) {
	case retryingAdapter, *retryingAdapter, checkedAdapterFunc, *checkedAdapterFunc, AdapterFunc, *AdapterFunc:
		return a
	default:
		return DefineAdapter(a.Decide)
	}
}

func (e Engine) prepare(req Request) (int, map[string]Thresholds, EscalationConfig, []Provider, Adapter, error) {
	if len(req.Questions) < 1 || len(req.Questions) > 100 {
		return 0, nil, EscalationConfig{}, nil, nil, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	budget := 24000
	for _, b := range []*StateBudget{e.StateBudget, req.StateBudget} {
		if b != nil {
			budget = b.MaxChars
		}
	}
	if budget < 1 {
		return 0, nil, EscalationConfig{}, nil, nil, invalid("invalid_budget", "maxChars must be positive")
	}
	baseThresholds := Thresholds{Accept: 0.8, Reject: 0.2}
	if e.Thresholds != nil {
		baseThresholds = *e.Thresholds
	}
	baseThresholds = baseThresholds.override(req.Thresholds)
	resolved := make(map[string]Thresholds, len(req.Questions))
	for name, q := range req.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return 0, nil, EscalationConfig{}, nil, nil, invalid("invalid_questions", "invalid question "+name)
		}
		t := baseThresholds.override(q.Thresholds)
		if err := t.validate(); err != nil {
			return 0, nil, EscalationConfig{}, nil, nil, err
		}
		resolved[name] = t
	}
	if e.Adapter == nil {
		return 0, nil, EscalationConfig{}, nil, nil, errors.New("missing adapter")
	}
	providers := slices.Clone(e.Providers)
	if len(req.Chunks) > 0 {
		for _, chunk := range req.Chunks {
			if strings.TrimSpace(chunk.ID) == "" {
				return 0, nil, EscalationConfig{}, nil, nil, invalid("invalid_chunk", "empty id")
			}
		}
		providers = append(providers, InlineProvider(req.Chunks, ProviderConfig{Name: "request", Timeout: 5 * time.Second}))
	}
	es := e.Escalation
	if es.EscalateOn == nil {
		es.EscalateOn = []string{"uncertain", "refusal"}
	}
	if es.ReEvaluate != "" && es.ReEvaluate != "unresolved" && es.ReEvaluate != "all" {
		return 0, nil, EscalationConfig{}, nil, nil, invalid("invalid_escalation", "invalid reEvaluate")
	}
	return budget, resolved, es, providers, normalizeEngineAdapter(e.Adapter), nil
}
