package decisioncontext

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

func ComputeInputHash(state string, qs Questions) string {
	canonical := map[string]any{}
	for name, q := range qs {
		criteria, _ := q.criteria()
		canonical[name] = map[string]any{"type": q.Type, "instructions": q.Instructions, "criteria": criteria}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{"questions": canonical, "state": state})
	// encoding/json always escapes JS line separators. Preserve literal backslashes.
	s := strings.TrimSuffix(b.String(), "\n")
	s = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(s)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

type Distribution struct {
	Counts map[string]int     `json:"counts"`
	Rates  map[string]float64 `json:"rates"`
}
type QuestionReport struct {
	Distribution
	Total int `json:"total"`
}
type ReplayReport struct {
	Distribution
	Thresholds         Thresholds                 `json:"thresholds"`
	TotalTraces        int                        `json:"totalTraces"`
	UncalibratedTraces int                        `json:"uncalibratedTraces"`
	TotalAnswers       int                        `json:"totalAnswers"`
	ByQuestion         map[string]*QuestionReport `json:"byQuestion"`
}

func distribution() Distribution {
	return Distribution{map[string]int{"accepted": 0, "rejected": 0, "refusal": 0, "uncertain": 0}, map[string]float64{}}
}
func (d Distribution) rates(n int) {
	for k, v := range d.Counts {
		d.Rates[k] = float64(v) / float64(max(1, n))
	}
}
func Replay(traces []DecisionTrace, t Thresholds) (ReplayReport, error) {
	r := ReplayReport{Distribution: distribution(), Thresholds: t, TotalTraces: len(traces), ByQuestion: map[string]*QuestionReport{}}
	if err := t.validate(); err != nil {
		return r, err
	}
	for _, trace := range traces {
		if !trace.Calibrated {
			r.UncalibratedTraces++
		}
		for name, a := range trace.Answers {
			q := r.ByQuestion[name]
			if q == nil {
				q = &QuestionReport{Distribution: distribution()}
				r.ByQuestion[name] = q
			}
			status := t.route(a)
			q.Counts[status]++
			q.Total++
			r.Counts[status]++
			r.TotalAnswers++
		}
	}
	r.rates(r.TotalAnswers)
	for _, q := range r.ByQuestion {
		q.rates(q.Total)
	}
	return r, nil
}
