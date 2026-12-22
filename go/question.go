package decisioncontext

import (
	"encoding/json"
	"strings"
)

// Questions maps question names to their typed definitions.
type Questions map[string]Question

// Question defines a single noul, choice, or score question.
type Question struct {
	Type         string              `json:"type"`
	Instructions *string             `json:"instructions,omitempty"`
	Criteria     json.RawMessage     `json:"criteria,omitempty"`
	Thresholds   *ThresholdsOverride `json:"thresholds,omitempty"`
}

// Noul creates a binary yes/no probability question.
func Noul(instructions string) Question {
	return Question{Type: "noul", Instructions: &instructions}
}

// Choice creates a named multi-option question with 2 to 255 options.
func Choice(options map[string]string, instructions ...string) Question {
	return buildQuestion("choice", options, instructions)
}

// Score creates an ordered rubric question with 2 to 10 levels (lowest first).
func Score(levels []string, instructions ...string) Question {
	return buildQuestion("score", levels, instructions)
}

func buildQuestion(kind string, criteria any, instructions []string) Question {
	raw, _ := json.Marshal(criteria)
	q := Question{Type: kind, Criteria: raw}
	if len(instructions) > 0 {
		q.Instructions = &instructions[0]
	}
	return q
}

func hasNonEmptyText(s *string) bool {
	return s != nil && strings.TrimSpace(*s) != ""
}

func (q Question) criteria() (any, bool) {
	switch q.Type {
	case "score":
		return q.scoreCriteria()
	case "choice":
		return q.choiceCriteria()
	case "noul":
		return q.noulCriteria()
	default:
		return nil, false
	}
}

func (q Question) scoreCriteria() ([]string, bool) {
	var levels []string
	if json.Unmarshal(q.Criteria, &levels) != nil || len(levels) < 2 || len(levels) > 10 {
		return nil, false
	}
	for _, level := range levels {
		if !hasNonEmptyText(&level) {
			return nil, false
		}
	}
	return levels, true
}

func (q Question) noulCriteria() (map[string]*string, bool) {
	var criteria map[string]*string
	if len(q.Criteria) > 0 && json.Unmarshal(q.Criteria, &criteria) != nil {
		return nil, false
	}
	if len(criteria) == 0 {
		return nil, hasNonEmptyText(q.Instructions)
	}
	for key := range criteria {
		if key != "true" && key != "false" {
			return nil, false
		}
	}
	normalized := map[string]*string{
		"true":  criteria["true"],
		"false": criteria["false"],
	}
	valid := hasNonEmptyText(q.Instructions) || hasNonEmptyText(normalized["true"]) || hasNonEmptyText(normalized["false"])
	return normalized, valid
}

func (q Question) choiceCriteria() (map[string]*string, bool) {
	var options map[string]*string
	if len(q.Criteria) > 0 && json.Unmarshal(q.Criteria, &options) != nil {
		return nil, false
	}
	for key, val := range options {
		if key == "" {
			return nil, false
		}
		if val != nil && *val == "" {
			options[key] = nil
		}
	}
	return options, len(options) >= 2 && len(options) <= 255
}

func wireQuestion(q Question) Question {
	q.Thresholds = nil
	if q.Instructions != nil {
		cleaned := sanitizeText(*q.Instructions)
		q.Instructions = &cleaned
	}
	criteria, _ := q.criteria()
	switch v := criteria.(type) {
	case []string:
		for i, level := range v {
			v[i] = sanitizeText(level)
		}
	case map[string]*string:
		for key, val := range v {
			if val != nil {
				cleaned := sanitizeText(*val)
				v[key] = &cleaned
			}
		}
	}
	q.Criteria, _ = json.Marshal(criteria)
	return q
}

func cloneQuestions(qs Questions) Questions {
	out := make(Questions, len(qs))
	for k, v := range qs {
		out[k] = v
	}
	return out
}
