package decisioncontext

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

type ProviderOutput struct {
	Name     string
	Priority int32
	Chunks   []ContextChunk
}

func normalize(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.ToValidUTF8(s, "�"))
}
func header(s string) string { return strings.ReplaceAll(normalize(s), "\n", " ") }
func Pack(outputs []ProviderOutput, budget int) (string, StateStats, error) {
	stats := StateStats{0, budget, []string{}, []string{}, []string{}}
	if budget < 1 {
		return "", stats, invalid("invalid_budget", "maxChars must be positive")
	}
	type item struct {
		ContextChunk
		source   string
		priority int32
	}
	var items []item
	for _, o := range outputs {
		for _, c := range o.Chunks {
			if strings.TrimSpace(c.ID) == "" {
				return "", stats, invalid("invalid_chunk", "empty id")
			}
			p := o.Priority
			if c.Priority != nil {
				p = *c.Priority
			}
			items = append(items, item{c, o.Name, p})
		}
	}
	// Stable sorting puts the winning occurrence of each ID first.
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(b.priority, a.priority) })
	seen := map[string]bool{}
	var state strings.Builder
	const suffix = "\n...[truncated]"
	for _, c := range items {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		h := "### [" + header(c.source) + "] " + header(c.ID) + "\n"
		if stats.CharCount > 0 {
			h = "\n\n" + h
		}
		for _, k := range slices.Sorted(maps.Keys(c.Metadata)) {
			h += header(k) + ": " + header(c.Metadata[k]) + "\n"
		}
		n := utf8.RuneCountInString(h)
		avail := budget - stats.CharCount - n
		body := normalize(c.Content)
		length := utf8.RuneCountInString(body)
		switch {
		case length <= avail:
			stats.IncludedChunks = append(stats.IncludedChunks, c.ID)
		case avail > len(suffix):
			body = string([]rune(body)[:avail-len(suffix)]) + suffix
			length = avail
			stats.TruncatedChunks = append(stats.TruncatedChunks, c.ID)
		default:
			stats.DroppedChunks = append(stats.DroppedChunks, c.ID)
			continue
		}
		state.WriteString(h)
		state.WriteString(body)
		stats.CharCount += n + length
	}
	return state.String(), stats, nil
}
