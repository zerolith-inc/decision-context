package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"
)

type fixtureProvider struct {
	ProviderConfig
	Chunks   []ContextChunk
	Behavior string
}

func providers(ps []fixtureProvider) []Provider {
	var out []Provider
	for _, p := range ps {
		out = append(out, NewProvider(p.ProviderConfig, func(context.Context, any) ([]ContextChunk, error) {
			switch p.Behavior {
			case "error":
				return nil, errors.New("failed")
			case "timeout":
				return nil, context.DeadlineExceeded
			}
			return p.Chunks, nil
		}))
	}
	return out
}

type fixture struct {
	Name, State, ExpectedInputHash, ExpectedError, ReEvaluate string
	EscalateOn                                                []string
	MaxChars                                                  int
	Providers                                                 []ProviderOutput
	Stage1Providers, EscalateProviders                        []fixtureProvider
	DefaultThresholds, Thresholds                             Thresholds
	RequestThresholds                                         *ThresholdsOverride
	Questions                                                 Questions
	RawAnswers, Stage1ModelAnswers, Stage2ModelAnswers        map[string]RawAnswer
	Traces                                                    []DecisionTrace
	Expected                                                  json.RawMessage
}

func check(t *testing.T, got, expected any) {
	t.Helper()
	norm := func(v any) any {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		var m any
		if e = json.Unmarshal(b, &m); e != nil {
			t.Fatal(e)
		}
		return m
	}
	if !reflect.DeepEqual(norm(got), norm(expected)) {
		t.Fatalf("got %#v want %#v", norm(got), norm(expected))
	}
}
func TestConformance(t *testing.T) {
	for _, suite := range []string{"state_packing", "routing", "escalation", "replay"} {
		data, err := os.ReadFile("../spec/conformance/" + suite + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var f struct{ Cases, HashCases, ReplayCases []fixture }
		if err = json.Unmarshal(data, &f); err != nil {
			t.Fatal(err)
		}
		cases := slices.Concat(f.Cases, f.HashCases, f.ReplayCases)
		if len(cases) == 0 {
			t.Fatal(suite)
		}
		for _, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				var got any
				var err error
				switch suite {
				case "state_packing":
					state, stats, e := Pack(c.Providers, c.MaxChars)
					err = e
					got = map[string]any{"state": state, "charCount": stats.CharCount, "includedChunks": stats.IncludedChunks, "truncatedChunks": stats.TruncatedChunks, "droppedChunks": stats.DroppedChunks}
				case "replay":
					if c.ExpectedInputHash != "" {
						check(t, ComputeInputHash(c.State, c.Questions), c.ExpectedInputHash)
						return
					}
					got, err = Replay(c.Traces, c.Thresholds)
				default:
					var states []string
					names := []string{}
					engine := Engine{Thresholds: &c.DefaultThresholds, Providers: providers(c.Stage1Providers), Escalation: EscalationConfig{providers(c.EscalateProviders), c.EscalateOn, c.ReEvaluate}, Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
						states = append(states, in.State)
						a := c.RawAnswers
						if suite == "escalation" {
							a = c.Stage1ModelAnswers
							if len(states) == 2 {
								names = slices.Sorted(maps.Keys(in.Questions))
								a = c.Stage2ModelAnswers
							}
						}
						return AdapterOutput{Answers: a}, nil
					})}
					req := Request{Questions: c.Questions, Thresholds: c.RequestThresholds}
					if suite == "escalation" {
						req.StateBudget = &StateBudget{c.MaxChars}
					}
					r, e := engine.Decide(t.Context(), req)
					err = e
					got = r.Answers
					if e == nil && suite == "escalation" {
						var second any
						if len(states) == 2 {
							second = states[1]
						}
						warnings := []string{}
						for _, w := range r.Metadata.Warnings {
							warnings = append(warnings, w.Provider)
						}
						got = map[string]any{"stage1State": states[0], "stage2State": second, "stage2EvaluatedQuestions": names, "answers": r.Answers, "warningProviders": warnings, "escalated": r.Metadata.Escalated, "stateStats": r.Metadata.StateStats}
					}
				}
				if c.ExpectedError != "" {
					var e *Error
					if !errors.As(err, &e) || e.Code != c.ExpectedError {
						t.Fatal(err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				check(t, got, c.Expected)
			})
		}
	}
}
