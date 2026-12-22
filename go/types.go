package decisioncontext

import (
	"encoding/json"
	"time"
)

// ContextChunk is a unit of context returned by a provider.
type ContextChunk struct {
	ID       string            `json:"id"`
	Content  string            `json:"content"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Priority *int32            `json:"priority,omitempty"`
}

// StateStats summarizes deterministic packing into the shared state string.
type StateStats struct {
	CharCount       int      `json:"charCount"`
	MaxChars        int      `json:"maxChars"`
	IncludedChunks  []string `json:"includedChunks"`
	TruncatedChunks []string `json:"truncatedChunks"`
	DroppedChunks   []string `json:"droppedChunks"`
}

// ProviderStat records execution metrics for one provider in a stage.
type ProviderStat struct {
	Name       string `json:"name"`
	Stage      int    `json:"stage"`
	Status     string `json:"status"`
	ChunkCount int    `json:"chunkCount"`
	LatencyMs  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
}

// ProviderWarning records a non-required provider failure or timeout.
type ProviderWarning struct {
	Provider string `json:"provider"`
	Stage    int    `json:"stage"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// RunStats holds timing, packing, and provider metrics shared between responses
// and decision traces.
type RunStats struct {
	InputHash       string         `json:"inputHash"`
	Escalated       bool           `json:"escalated"`
	StateStats      StateStats     `json:"stateStats"`
	ProviderStats   []ProviderStat `json:"providerStats"`
	LatencyMs       int64          `json:"latencyMs"`
	Stage1LatencyMs int64          `json:"stage1LatencyMs"`
	Stage2LatencyMs *int64         `json:"stage2LatencyMs"`
}

// Metadata extends RunStats with non-fatal provider warnings.
type Metadata struct {
	RunStats
	Warnings []ProviderWarning `json:"warnings"`
}

// DecisionTrace captures an auditable record of a decision run for offline replay.
// Raw State is omitted by default (ZDR).
type DecisionTrace struct {
	RunStats
	TraceVersion string               `json:"traceVersion"`
	Timestamp    time.Time            `json:"timestamp"`
	Model        string               `json:"model"`
	Calibrated   bool                 `json:"calibrated"`
	Answers      map[string]RawAnswer `json:"answers"`
	State        *string              `json:"state,omitempty"`
}

// Usage holds normalized token counts returned by a model adapter.
type Usage struct {
	InputTokens  *int `json:"inputTokens,omitempty"`
	OutputTokens *int `json:"outputTokens,omitempty"`
}

// RawAnswer is the unrouted answer produced by a model adapter for one question.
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

// RoutedAnswer pairs a RawAnswer with its threshold routing status.
type RoutedAnswer struct {
	Status     string     `json:"status"`
	Thresholds Thresholds `json:"thresholds"`
	Answer     RawAnswer  `json:"answer"`
}
