package decisioncontext

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// ComputeInputHash returns the lowercase hex SHA-256 hash of the canonical JSON
// representation of state and questions (with local thresholds stripped).
func ComputeInputHash(state string, qs Questions) string {
	canonical := make(map[string]any, len(qs))
	for name, q := range qs {
		criteria, _ := q.criteria()
		canonical[name] = map[string]any{
			"type":         q.Type,
			"instructions": q.Instructions,
			"criteria":     criteria,
		}
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"questions": canonical,
		"state":     state,
	})

	// encoding/json always escapes JS line separators. Preserve literal backslashes.
	s := strings.TrimSuffix(buf.String(), "\n")
	s = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(s)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}
