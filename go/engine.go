package decisioncontext

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// StateBudget controls the maximum Unicode code points packed into state.
type StateBudget struct {
	MaxChars int `json:"maxChars"`
}

// Request specifies the questions and optional per-request context and overrides.
type Request struct {
	Questions   Questions           `json:"questions"`
	Chunks      []ContextChunk      `json:"chunks,omitempty"`
	Input       any                 `json:"input,omitempty"`
	Model       string              `json:"model,omitempty"`
	Thresholds  *ThresholdsOverride `json:"thresholds,omitempty"`
	StateBudget *StateBudget        `json:"stateBudget,omitempty"`
}

// Response contains the routed answers and execution metadata from Decide.
type Response struct {
	Model      string                  `json:"model"`
	Calibrated bool                    `json:"calibrated"`
	Answers    map[string]RoutedAnswer `json:"answers"`
	Metadata   Metadata                `json:"metadata"`
}

// EscalationConfig configures optional single-step Stage 2 evidence collection.
type EscalationConfig struct {
	EscalateProviders []Provider
	EscalateOn        []string
	ReEvaluate        string
}

// TraceSink receives a DecisionTrace after each successful Decide call.
type TraceSink func(DecisionTrace)

// Engine orchestrates providers, deterministic packing, model invocation,
// routing, optional Stage 2 escalation, and trace emission.
type Engine struct {
	Adapter                Adapter
	Providers              []Provider
	Thresholds             *Thresholds
	StateBudget            *StateBudget
	Escalation             EscalationConfig
	TraceSink              TraceSink
	IncludeRawStateInTrace bool
}

// Decide executes the decision pipeline for req and returns routed answers.
func (e Engine) Decide(ctx context.Context, req Request) (Response, error) {
	start := time.Now()
	budget, resolved, es, stage1Providers, err := e.prepare(req)
	if err != nil {
		return Response{}, err
	}

	resp := Response{
		Answers:  map[string]RoutedAnswer{},
		Metadata: Metadata{Warnings: []ProviderWarning{}, RunStats: RunStats{ProviderStats: []ProviderStat{}}},
	}

	var outputs []ProviderOutput
	var state string
	currentProviders, currentQuestions := stage1Providers, req.Questions

	for stage := 1; stage <= 2; stage++ {
		stageStart := time.Now()
		batch, err := collectProviders(ctx, currentProviders, req.Input, stage, &resp.Metadata)
		if err != nil {
			return Response{}, err
		}
		outputs = append(outputs, batch...)
		if state, resp.Metadata.StateStats, err = Pack(outputs, budget); err != nil {
			return Response{}, err
		}
		if err := ctx.Err(); err != nil {
			return Response{}, err
		}

		out, err := e.Adapter.Decide(ctx, AdapterInput{State: state, Questions: currentQuestions, Model: req.Model})
		if err != nil {
			return Response{}, err
		}
		resp.Model = out.Model
		if stage == 1 || es.ReEvaluate == "all" || len(currentQuestions) == len(req.Questions) {
			resp.Calibrated = out.Calibrated
		} else {
			resp.Calibrated = resp.Calibrated && out.Calibrated
		}

		pending := Questions{}
		for name, q := range currentQuestions {
			answer, t := out.Answers[name], resolved[name]
			status := Route(answer, t)
			resp.Answers[name] = RoutedAnswer{Status: status, Thresholds: t, Answer: answer}
			if slices.Contains(es.EscalateOn, status) {
				pending[name] = q
			}
		}

		elapsed := time.Since(stageStart).Milliseconds()
		if stage == 2 {
			resp.Metadata.Stage2LatencyMs = &elapsed
			break
		}
		resp.Metadata.Stage1LatencyMs = elapsed
		if len(pending) == 0 || len(es.EscalateProviders) == 0 {
			break
		}
		resp.Metadata.Escalated = true
		currentProviders = es.EscalateProviders
		if es.ReEvaluate != "all" {
			currentQuestions = pending
		}
	}

	resp.Metadata.InputHash = ComputeInputHash(state, req.Questions)
	resp.Metadata.LatencyMs = time.Since(start).Milliseconds()
	e.emitTrace(resp, state)
	return resp, nil
}

func (e Engine) emitTrace(resp Response, state string) {
	if e.TraceSink == nil {
		return
	}
	trace := DecisionTrace{
		RunStats:     resp.Metadata.RunStats,
		TraceVersion: "0.1",
		Timestamp:    time.Now().UTC(),
		Model:        resp.Model,
		Calibrated:   resp.Calibrated,
		Answers:      make(map[string]RawAnswer, len(resp.Answers)),
	}
	for name, routed := range resp.Answers {
		trace.Answers[name] = routed.Answer
	}
	if e.IncludeRawStateInTrace {
		trace.State = &state
	}
	e.TraceSink(trace)
}

func (e Engine) prepare(req Request) (int, map[string]Thresholds, EscalationConfig, []Provider, error) {
	if len(req.Questions) < 1 || len(req.Questions) > 100 {
		return 0, nil, EscalationConfig{}, nil, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	budget := 24000
	for _, b := range []*StateBudget{e.StateBudget, req.StateBudget} {
		if b != nil {
			budget = b.MaxChars
		}
	}
	if budget < 1 {
		return 0, nil, EscalationConfig{}, nil, invalid("invalid_budget", "maxChars must be positive")
	}
	baseThresholds := Thresholds{Accept: 0.8, Reject: 0.2}
	if e.Thresholds != nil {
		baseThresholds = *e.Thresholds
	}
	baseThresholds = baseThresholds.override(req.Thresholds)
	resolved := make(map[string]Thresholds, len(req.Questions))
	for name, q := range req.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return 0, nil, EscalationConfig{}, nil, invalid("invalid_questions", "invalid question "+name)
		}
		t := baseThresholds.override(q.Thresholds)
		if err := t.validate(); err != nil {
			return 0, nil, EscalationConfig{}, nil, err
		}
		resolved[name] = t
	}
	if e.Adapter == nil {
		return 0, nil, EscalationConfig{}, nil, errors.New("missing adapter")
	}
	providers := slices.Clone(e.Providers)
	if len(req.Chunks) > 0 {
		for _, chunk := range req.Chunks {
			if strings.TrimSpace(chunk.ID) == "" {
				return 0, nil, EscalationConfig{}, nil, invalid("invalid_chunk", "empty id")
			}
		}
		providers = append(providers, InlineProvider(req.Chunks, ProviderConfig{Name: "request", Timeout: 5 * time.Second}))
	}
	es := e.Escalation
	if es.EscalateOn == nil {
		es.EscalateOn = []string{"uncertain", "refusal"}
	}
	if es.ReEvaluate != "" && es.ReEvaluate != "unresolved" && es.ReEvaluate != "all" {
		return 0, nil, EscalationConfig{}, nil, invalid("invalid_escalation", "invalid reEvaluate")
	}
	return budget, resolved, es, providers, nil
}
