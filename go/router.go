package decisioncontext

// Thresholds defines the accept and reject boundaries used for routing.
type Thresholds struct {
	Accept float64 `json:"accept"`
	Reject float64 `json:"reject"`
}

// ThresholdsOverride selectively overrides accept and/or reject thresholds.
type ThresholdsOverride struct {
	Accept *float64 `json:"accept,omitempty"`
	Reject *float64 `json:"reject,omitempty"`
}

func (t Thresholds) override(o *ThresholdsOverride) Thresholds {
	if o == nil {
		return t
	}
	if o.Accept != nil {
		t.Accept = *o.Accept
	}
	if o.Reject != nil {
		t.Reject = *o.Reject
	}
	return t
}

func (t Thresholds) validate() error {
	if !(0 <= t.Reject && t.Reject <= t.Accept && t.Accept <= 1) {
		return invalid("invalid_thresholds", "expected 0 <= reject <= accept <= 1")
	}
	return nil
}

// Route maps a RawAnswer to accepted, rejected, uncertain, or refusal using the
// provided Thresholds.
func Route(answer RawAnswer, thresholds Thresholds) string {
	if answer.Type == "refusal" {
		return "refusal"
	}
	value := answer.Confidence
	if answer.Type == "noul" {
		value = answer.Noul
	}
	if value >= thresholds.Accept {
		return "accepted"
	}
	if value <= thresholds.Reject {
		return "rejected"
	}
	return "uncertain"
}
