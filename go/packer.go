package decisioncontext

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

const truncationSuffix = "\n...[truncated]"

// ProviderOutput groups the chunks returned by a single provider.
type ProviderOutput struct {
	Name     string
	Priority int32
	Chunks   []ContextChunk
}

func normalizeNewlines(s string) string {
	valid := strings.ToValidUTF8(s, "\uFFFD")
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(valid)
}

func sanitizeHeader(s string) string {
	return strings.ReplaceAll(normalizeNewlines(s), "\n", " ")
}

func formatChunkHeader(source string, chunk ContextChunk, hasPriorContent bool) string {
	var b strings.Builder
	if hasPriorContent {
		b.WriteString("\n\n")
	}
	b.WriteString("### [")
	b.WriteString(sanitizeHeader(source))
	b.WriteString("] ")
	b.WriteString(sanitizeHeader(chunk.ID))
	b.WriteByte('\n')
	for _, key := range slices.Sorted(maps.Keys(chunk.Metadata)) {
		b.WriteString(sanitizeHeader(key))
		b.WriteString(": ")
		b.WriteString(sanitizeHeader(chunk.Metadata[key]))
		b.WriteByte('\n')
	}
	return b.String()
}

// Pack deduplicates, sorts, and deterministically packs provider chunks into a
// single state string bounded by budget Unicode code points.
func Pack(outputs []ProviderOutput, budget int) (string, StateStats, error) {
	stats := StateStats{
		MaxChars:        budget,
		IncludedChunks:  []string{},
		TruncatedChunks: []string{},
		DroppedChunks:   []string{},
	}
	if budget < 1 {
		return "", stats, invalid("invalid_budget", "maxChars must be positive")
	}

	type candidate struct {
		chunk    ContextChunk
		source   string
		priority int32
	}

	var candidates []candidate
	for _, output := range outputs {
		for _, chunk := range output.Chunks {
			if strings.TrimSpace(chunk.ID) == "" {
				return "", stats, invalid("invalid_chunk", "empty id")
			}
			priority := output.Priority
			if chunk.Priority != nil {
				priority = *chunk.Priority
			}
			candidates = append(candidates, candidate{
				chunk:    chunk,
				source:   output.Name,
				priority: priority,
			})
		}
	}

	// Stable sort preserves registration order on ties, so the first occurrence wins dedup.
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		return cmp.Compare(b.priority, a.priority)
	})

	seen := make(map[string]bool, len(candidates))
	var state strings.Builder
	suffixLen := utf8.RuneCountInString(truncationSuffix)

	for _, item := range candidates {
		if seen[item.chunk.ID] {
			continue
		}
		seen[item.chunk.ID] = true

		header := formatChunkHeader(item.source, item.chunk, stats.CharCount > 0)
		headerLen := utf8.RuneCountInString(header)
		avail := budget - stats.CharCount - headerLen
		body := normalizeNewlines(item.chunk.Content)
		bodyLen := utf8.RuneCountInString(body)

		switch {
		case bodyLen <= avail:
			stats.IncludedChunks = append(stats.IncludedChunks, item.chunk.ID)
		case avail >= 1+suffixLen:
			body = string([]rune(body)[:avail-suffixLen]) + truncationSuffix
			bodyLen = avail
			stats.TruncatedChunks = append(stats.TruncatedChunks, item.chunk.ID)
		default:
			stats.DroppedChunks = append(stats.DroppedChunks, item.chunk.ID)
			continue
		}

		state.WriteString(header)
		state.WriteString(body)
		stats.CharCount += headerLen + bodyLen
	}

	return state.String(), stats, nil
}
