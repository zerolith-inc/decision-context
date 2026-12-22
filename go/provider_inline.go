package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"
)

// InlineProvider builds a Provider from []ContextChunk, map[string]string, or
// map[string]any. Structured values are serialized as indented sorted-key JSON.
func InlineProvider(data any, opts ...ProviderConfig) Provider {
	var cfg ProviderConfig
	if len(opts) > 0 {
		cfg = opts[0]
	}
	cfg = defaultProviderConfig(cfg, "inline", time.Second)

	return NewProvider(cfg, func(context.Context, any) ([]ContextChunk, error) {
		if chunks, ok := data.([]ContextChunk); ok {
			return chunks, nil
		}

		var values map[string]any
		switch v := data.(type) {
		case map[string]any:
			values = v
		case map[string]string:
			values = make(map[string]any, len(v))
			for key, val := range v {
				values[key] = val
			}
		default:
			return nil, errors.New("expected chunks or a string-keyed map")
		}

		chunks := make([]ContextChunk, 0, len(values))
		for _, key := range slices.Sorted(maps.Keys(values)) {
			content, ok := values[key].(string)
			if !ok {
				encoded, err := json.MarshalIndent(values[key], "", "  ")
				if err != nil {
					return nil, err
				}
				content = string(encoded)
			}
			chunks = append(chunks, ContextChunk{ID: key, Content: content})
		}
		return chunks, nil
	})
}
