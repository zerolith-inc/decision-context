// Package decisioncontext assembles shared context and routes model decisions.
package decisioncontext

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string       { return e.Code + ": " + e.Err.Error() }
func (e *Error) Unwrap() error       { return e.Err }
func invalid(code, msg string) error { return &Error{code, fmt.Errorf("%s", msg)} }

type Questions map[string]Question
type Question struct {
	Type         string              `json:"type"`
	Instructions *string             `json:"instructions,omitempty"`
	Criteria     json.RawMessage     `json:"criteria,omitempty"`
	Thresholds   *ThresholdsOverride `json:"thresholds,omitempty"`
}

func Noul(instructions string) Question { return Question{Type: "noul", Instructions: &instructions} }
func Choice(options map[string]string, instructions ...string) Question {
	return question("choice", options, instructions)
}
func Score(levels []string, instructions ...string) Question {
	return question("score", levels, instructions)
}
func question(kind string, criteria any, instructions []string) Question {
	b, _ := json.Marshal(criteria)
	q := Question{Type: kind, Criteria: b}
	if len(instructions) > 0 {
		q.Instructions = &instructions[0]
	}
	return q
}
func nonempty(s *string) bool { return s != nil && strings.TrimSpace(*s) != "" }
func (q Question) criteria() (any, bool) {
	switch q.Type {
	case "score":
		var levels []string
		if json.Unmarshal(q.Criteria, &levels) != nil || len(levels) < 2 || len(levels) > 10 {
			return nil, false
		}
		for _, s := range levels {
			if !nonempty(&s) {
				return nil, false
			}
		}
		return levels, true
	case "choice", "noul":
		var m map[string]*string
		if len(q.Criteria) > 0 && json.Unmarshal(q.Criteria, &m) != nil {
			return nil, false
		}
		if q.Type == "noul" {
			if len(m) == 0 {
				return nil, nonempty(q.Instructions)
			}
			for k := range m {
				if k != "true" && k != "false" {
					return nil, false
				}
			}
			return map[string]*string{"true": m["true"], "false": m["false"]}, nonempty(q.Instructions) || nonempty(m["true"]) || nonempty(m["false"])
		}
		for k, v := range m {
			if k == "" {
				return nil, false
			}
			if v != nil && *v == "" {
				m[k] = nil
			}
		}
		return m, len(m) >= 2 && len(m) <= 255
	}
	return nil, false
}

type RawAnswer struct {
	Type          string             `json:"type"`
	Noul          float64            `json:"noul"`
	Choice        string             `json:"choice"`
	Score         float64            `json:"score"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Reason        string             `json:"reason,omitempty"`
}

// MarshalJSON preserves meaningful zero values while omitting unrelated fields.
func (a RawAnswer) MarshalJSON() ([]byte, error) {
	m := map[string]any{"type": a.Type}
	switch a.Type {
	case "noul":
		m["noul"] = a.Noul
	case "choice", "score":
		m["confidence"] = a.Confidence
		m["probabilities"] = a.Probabilities
		if a.Type == "choice" {
			m["choice"] = a.Choice
		} else {
			m["score"] = a.Score
		}
	case "refusal":
		if a.Reason != "" {
			m["reason"] = a.Reason
		}
	}
	return json.Marshal(m)
}

type RoutedAnswer struct {
	Status     string     `json:"status"`
	Thresholds Thresholds `json:"thresholds"`
	Answer     RawAnswer  `json:"answer"`
}
type ContextChunk struct {
	ID       string            `json:"id"`
	Content  string            `json:"content"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Priority *int32            `json:"priority,omitempty"`
}
type ProviderConfig struct {
	Name     string        `json:"name"`
	Priority int32         `json:"priority"`
	Timeout  time.Duration `json:"-"`
	Required bool          `json:"required"`
}
type ProviderStat struct {
	Name       string `json:"name"`
	Stage      int    `json:"stage"`
	Status     string `json:"status"`
	ChunkCount int    `json:"chunkCount"`
	LatencyMs  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
}
type ProviderWarning struct {
	Provider string `json:"provider"`
	Stage    int    `json:"stage"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}
type StateStats struct {
	CharCount       int      `json:"charCount"`
	MaxChars        int      `json:"maxChars"`
	IncludedChunks  []string `json:"includedChunks"`
	TruncatedChunks []string `json:"truncatedChunks"`
	DroppedChunks   []string `json:"droppedChunks"`
}
type RunStats struct {
	InputHash       string         `json:"inputHash"`
	Escalated       bool           `json:"escalated"`
	StateStats      StateStats     `json:"stateStats"`
	ProviderStats   []ProviderStat `json:"providerStats"`
	LatencyMs       int64          `json:"latencyMs"`
	Stage1LatencyMs int64          `json:"stage1LatencyMs"`
	Stage2LatencyMs *int64         `json:"stage2LatencyMs"`
}
type Metadata struct {
	RunStats
	Warnings []ProviderWarning `json:"warnings"`
}
type DecisionTrace struct {
	RunStats
	TraceVersion string               `json:"traceVersion"`
	Timestamp    time.Time            `json:"timestamp"`
	Model        string               `json:"model"`
	Calibrated   bool                 `json:"calibrated"`
	Answers      map[string]RawAnswer `json:"answers"`
	State        *string              `json:"state,omitempty"`
}
