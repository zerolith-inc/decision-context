package decisioncontext

import (
	"fmt"
	"math"
	"strings"
)

func verifyAdapterOutput(qs Questions, out AdapterOutput) error {
	for key, q := range qs {
		if answer, ok := out.Answers[key]; !ok || !validAnswer(q, answer) {
			return fmt.Errorf("adapter protocol: missing or invalid answer for %q", key)
		}
	}
	return nil
}

func isProbability(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

func validAnswer(q Question, a RawAnswer) bool {
	if a.Type == "refusal" {
		return true
	}
	if a.Type != q.Type {
		return false
	}
	if a.Type == "noul" {
		return isProbability(a.Noul)
	}
	if !isProbability(a.Confidence) || len(a.Probabilities) == 0 {
		return false
	}
	for _, prob := range a.Probabilities {
		if !isProbability(prob) {
			return false
		}
	}
	criteria, _ := q.criteria()
	switch options := criteria.(type) {
	case []string:
		return a.Score >= 0 && a.Score <= float64(len(options)-1) && allScoreIndexes(a.Probabilities, len(options))
	case map[string]*string:
		return validChoice(options, a.Choice, a.Probabilities)
	default:
		return false
	}
}

func validChoice(options map[string]*string, choice string, probs map[string]float64) bool {
	if _, ok := options[choice]; !ok {
		return false
	}
	for key := range probs {
		if _, ok := options[key]; !ok {
			return false
		}
	}
	return true
}

func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 32 && r != '\t' && r != '\n' && r != '\r') ||
			(r >= 127 && r <= 159) || (r >= 0xfdd0 && r <= 0xfdef) ||
			r == 0xfffe || r == 0xffff {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}
