package decisioncontext

type Thresholds struct {
	Accept float64 `json:"accept"`
	Reject float64 `json:"reject"`
}
type ThresholdsOverride struct {
	Accept *float64 `json:"accept,omitempty"`
	Reject *float64 `json:"reject,omitempty"`
}

func (t Thresholds) override(o *ThresholdsOverride) Thresholds {
	if o != nil {
		if o.Accept != nil {
			t.Accept = *o.Accept
		}
		if o.Reject != nil {
			t.Reject = *o.Reject
		}
	}
	return t
}
func (t Thresholds) validate() error {
	if !(0 <= t.Reject && t.Reject <= t.Accept && t.Accept <= 1) {
		return invalid("invalid_thresholds", "expected 0 <= reject <= accept <= 1")
	}
	return nil
}
func (t Thresholds) route(a RawAnswer) string {
	if a.Type == "refusal" {
		return "refusal"
	}
	v := a.Confidence
	if a.Type == "noul" {
		v = a.Noul
	}
	if v >= t.Accept {
		return "accepted"
	}
	if v <= t.Reject {
		return "rejected"
	}
	return "uncertain"
}
