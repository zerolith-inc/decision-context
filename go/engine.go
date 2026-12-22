package decisioncontext

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

type StateBudget struct {
	MaxChars int `json:"maxChars"`
}
type Request struct {
	Questions   Questions           `json:"questions"`
	Chunks      []ContextChunk      `json:"chunks,omitempty"`
	Input       any                 `json:"input,omitempty"`
	Model       string              `json:"model,omitempty"`
	Thresholds  *ThresholdsOverride `json:"thresholds,omitempty"`
	StateBudget *StateBudget        `json:"stateBudget,omitempty"`
}
type Response struct {
	Model      string                  `json:"model"`
	Calibrated bool                    `json:"calibrated"`
	Answers    map[string]RoutedAnswer `json:"answers"`
	Metadata   Metadata                `json:"metadata"`
}
type EscalationConfig struct {
	EscalateProviders []Provider
	EscalateOn        []string
	ReEvaluate        string
}
type TraceSink func(DecisionTrace)
type Engine struct {
	Adapter                Adapter
	Providers              []Provider
	Thresholds             *Thresholds
	StateBudget            *StateBudget
	Escalation             EscalationConfig
	TraceSink              TraceSink
	IncludeRawStateInTrace bool
}

func (e Engine) Decide(ctx context.Context, req Request) (Response, error) {
	start := time.Now()
	var r Response
	if len(req.Questions) < 1 || len(req.Questions) > 100 {
		return r, invalid("invalid_questions", "expected 1 to 100 questions")
	}
	budget := 24000
	for _, b := range []*StateBudget{e.StateBudget, req.StateBudget} {
		if b != nil {
			budget = b.MaxChars
		}
	}
	if budget < 1 {
		return r, invalid("invalid_budget", "maxChars must be positive")
	}
	thresholds := Thresholds{.8, .2}
	if e.Thresholds != nil {
		thresholds = *e.Thresholds
	}
	if err := thresholds.validate(); err != nil {
		return r, err
	}
	thresholds = thresholds.override(req.Thresholds)
	if err := thresholds.validate(); err != nil {
		return r, err
	}
	resolved := map[string]Thresholds{}
	for name, q := range req.Questions {
		if _, ok := q.criteria(); !ok || name == "" {
			return r, invalid("invalid_questions", "invalid question "+name)
		}
		resolved[name] = thresholds.override(q.Thresholds)
		if err := resolved[name].validate(); err != nil {
			return r, err
		}
	}
	if e.Adapter == nil {
		return r, errors.New("missing adapter")
	}
	ps := slices.Clone(e.Providers)
	if len(req.Chunks) > 0 {
		for _, c := range req.Chunks {
			if strings.TrimSpace(c.ID) == "" {
				return r, invalid("invalid_chunk", "empty id")
			}
		}
		ps = append(ps, NewProvider(ProviderConfig{Name: "request"}, func(context.Context, any) ([]ContextChunk, error) { return req.Chunks, nil }))
	}
	es := e.Escalation
	if es.EscalateOn == nil {
		es.EscalateOn = []string{"uncertain", "refusal"}
	}
	if es.ReEvaluate != "" && es.ReEvaluate != "unresolved" && es.ReEvaluate != "all" {
		return r, invalid("invalid_escalation", "invalid reEvaluate")
	}
	r.Answers = map[string]RoutedAnswer{}
	m := &r.Metadata
	m.ProviderStats = []ProviderStat{}
	m.Warnings = []ProviderWarning{}
	var outputs []ProviderOutput
	var state string
	qs := req.Questions
	for stage := 1; stage <= 2; stage++ {
		at := time.Now()
		batch, err := collect(ctx, ps, req.Input, stage, m)
		if err != nil {
			return Response{}, err
		}
		outputs = append(outputs, batch...)
		state, m.StateStats, err = Pack(outputs, budget)
		if err != nil {
			return Response{}, err
		}
		if err = ctx.Err(); err != nil {
			return Response{}, err
		}
		adapter, ok := e.Adapter.(AdapterFunc)
		if !ok {
			adapter = e.Adapter.Decide
		}
		out, err := adapter.Decide(ctx, AdapterInput{state, qs, req.Model})
		if err != nil {
			return Response{}, err
		}
		r.Model = out.Model
		r.Calibrated = out.Calibrated && (stage == 1 || r.Calibrated || len(qs) == len(req.Questions))
		pending := Questions{}
		for k, q := range qs {
			a := out.Answers[k]
			t := resolved[k]
			status := t.route(a)
			r.Answers[k] = RoutedAnswer{status, t, a}
			if slices.Contains(es.EscalateOn, status) {
				pending[k] = q
			}
		}
		elapsed := time.Since(at).Milliseconds()
		if stage == 2 {
			m.Stage2LatencyMs = &elapsed
			break
		}
		m.Stage1LatencyMs = elapsed
		if len(pending) == 0 || len(es.EscalateProviders) == 0 {
			break
		}
		m.Escalated = true
		ps = es.EscalateProviders
		if es.ReEvaluate != "all" {
			qs = pending
		}
	}
	m.InputHash = ComputeInputHash(state, req.Questions)
	m.LatencyMs = time.Since(start).Milliseconds()
	if e.TraceSink != nil {
		trace := DecisionTrace{RunStats: m.RunStats, TraceVersion: "0.1", Timestamp: time.Now().UTC(), Model: r.Model, Calibrated: r.Calibrated, Answers: map[string]RawAnswer{}}
		for k, a := range r.Answers {
			trace.Answers[k] = a.Answer
		}
		if e.IncludeRawStateInTrace {
			trace.State = &state
		}
		e.TraceSink(trace)
	}
	return r, nil
}
