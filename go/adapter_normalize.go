package decisioncontext

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

func clampProbability(v float64) float64 {
	return min(1, max(0, v))
}

func normalizeUsage(raw json.RawMessage) *Usage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var wire struct {
		InputTokens       *int `json:"inputTokens"`
		InputTokensSnake  *int `json:"input_tokens"`
		PromptTokens      *int `json:"prompt_tokens"`
		OutputTokens      *int `json:"outputTokens"`
		OutputTokensSnake *int `json:"output_tokens"`
		CompletionTokens  *int `json:"completion_tokens"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return nil
	}
	input := firstNonNilInt(wire.InputTokens, wire.InputTokensSnake, wire.PromptTokens)
	output := firstNonNilInt(wire.OutputTokens, wire.OutputTokensSnake, wire.CompletionTokens)
	if input == nil && output == nil {
		return nil
	}
	return &Usage{
		InputTokens:  input,
		OutputTokens: output,
	}
}

func firstNonNilInt(values ...*int) *int {
	for _, v := range values {
		if v != nil {
			copied := *v
			return &copied
		}
	}
	return nil
}

func parseSystemOneResponse(data []byte, qs Questions, defaultModel string) (AdapterOutput, error) {
	var envelope struct {
		Model   string                     `json:"model"`
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   json.RawMessage            `json:"usage"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return AdapterOutput{}, err
	}

	out := AdapterOutput{
		Model:      cmp.Or(envelope.Model, defaultModel),
		Calibrated: true,
		Answers:    make(map[string]RawAnswer, len(qs)),
		Usage:      normalizeUsage(envelope.Usage),
	}
	for key, q := range qs {
		answer, err := parseAnswer(envelope.Answers[key], q)
		if err != nil {
			return AdapterOutput{}, fmt.Errorf("adapter protocol for %q: %w", key, err)
		}
		out.Answers[key] = answer
	}
	return out, nil
}

func parseAnswer(raw json.RawMessage, q Question) (RawAnswer, error) {
	var wire struct {
		Type          string              `json:"type"`
		Choice        string              `json:"choice"`
		Reason        string              `json:"reason"`
		Refusal       any                 `json:"refusal"`
		Noul          *float64            `json:"noul"`
		Confidence    *float64            `json:"confidence"`
		Score         *float64            `json:"score"`
		Probabilities map[string]*float64 `json:"probabilities"`
		Scores        map[string]*float64 `json:"scores"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return RawAnswer{}, err
	}

	refusalReason, _ := wire.Refusal.(string)
	if wire.Type == "refusal" || wire.Refusal == true || refusalReason != "" {
		return RawAnswer{
			Type:   "refusal",
			Reason: cmp.Or(wire.Reason, refusalReason),
		}, nil
	}
	if wire.Type != "" && wire.Type != q.Type {
		return RawAnswer{}, errors.New("wrong answer type")
	}

	answer := RawAnswer{Type: q.Type}
	if q.Type == "noul" {
		if wire.Noul == nil {
			return RawAnswer{}, errors.New("missing noul")
		}
		answer.Noul = clampProbability(*wire.Noul)
		return answer, nil
	}

	values := wire.Probabilities
	if values == nil {
		values = wire.Scores
	}
	if len(values) == 0 {
		return RawAnswer{}, errors.New("missing probabilities")
	}

	probs := make(map[string]float64, len(values))
	for key, val := range values {
		if val == nil || !isProbability(*val) {
			return RawAnswer{}, errors.New("invalid probability")
		}
		probs[key] = *val
		answer.Confidence = max(answer.Confidence, *val)
	}

	criteria, _ := q.criteria()
	switch options := criteria.(type) {
	case []string:
		if !allScoreIndexes(probs, len(options)) {
			indexed := make(map[string]float64, len(probs))
			for label, val := range probs {
				idx := slices.Index(options, label)
				if idx < 0 {
					return RawAnswer{}, errors.New("invalid score label")
				}
				indexed[strconv.Itoa(idx)] = val
			}
			probs = indexed
		}
	case map[string]*string:
		if !validChoice(options, wire.Choice, probs) {
			return RawAnswer{}, errors.New("invalid choice or probability key")
		}
	}

	answer.Probabilities = probs
	if wire.Confidence != nil {
		answer.Confidence = *wire.Confidence
	}

	if q.Type == "score" {
		if wire.Score == nil {
			return RawAnswer{}, errors.New("missing score")
		}
		answer.Score = *wire.Score
	} else {
		answer.Choice = wire.Choice
	}
	return answer, nil
}

func allScoreIndexes(probs map[string]float64, count int) bool {
	for key := range probs {
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 || idx >= count || strconv.Itoa(idx) != key {
			return false
		}
	}
	return true
}
