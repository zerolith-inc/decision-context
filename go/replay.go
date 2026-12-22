package decisioncontext

// Distribution holds raw counts and normalized rates across routing statuses.
type Distribution struct {
	Counts map[string]int     `json:"counts"`
	Rates  map[string]float64 `json:"rates"`
}

// QuestionReport holds per-question replay statistics.
type QuestionReport struct {
	Distribution
	Total int `json:"total"`
}

// ReplayReport summarizes offline re-routing of recorded DecisionTraces.
type ReplayReport struct {
	Distribution
	Thresholds         Thresholds                 `json:"thresholds"`
	TotalTraces        int                        `json:"totalTraces"`
	UncalibratedTraces int                        `json:"uncalibratedTraces"`
	TotalAnswers       int                        `json:"totalAnswers"`
	ByQuestion         map[string]*QuestionReport `json:"byQuestion"`
}

func newDistribution() Distribution {
	return Distribution{
		Counts: map[string]int{
			"accepted":  0,
			"rejected":  0,
			"refusal":   0,
			"uncertain": 0,
		},
		Rates: map[string]float64{},
	}
}

func (d Distribution) computeRates(total int) {
	denom := float64(max(1, total))
	for status, count := range d.Counts {
		d.Rates[status] = float64(count) / denom
	}
}

// Replay re-routes recorded traces against new thresholds with no model calls.
func Replay(traces []DecisionTrace, thresholds Thresholds) (ReplayReport, error) {
	report := ReplayReport{
		Distribution: newDistribution(),
		Thresholds:   thresholds,
		TotalTraces:  len(traces),
		ByQuestion:   map[string]*QuestionReport{},
	}
	if err := thresholds.validate(); err != nil {
		return report, err
	}

	for _, trace := range traces {
		if !trace.Calibrated {
			report.UncalibratedTraces++
		}
		for name, answer := range trace.Answers {
			qReport := report.ByQuestion[name]
			if qReport == nil {
				qReport = &QuestionReport{Distribution: newDistribution()}
				report.ByQuestion[name] = qReport
			}
			status := Route(answer, thresholds)
			qReport.Counts[status]++
			qReport.Total++
			report.Counts[status]++
			report.TotalAnswers++
		}
	}

	report.computeRates(report.TotalAnswers)
	for _, qReport := range report.ByQuestion {
		qReport.computeRates(qReport.Total)
	}
	return report, nil
}
