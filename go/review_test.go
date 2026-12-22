package decisioncontext

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScoreKeyMode(t *testing.T) {
	q := Score([]string{"1", "2"})
	for _, keys := range []string{`{"1":0.9,"2":0.1}`, `{"0":0.9,"1":0.1}`} {
		a, err := parseAnswer([]byte(`{"score":1,"probabilities":`+keys+`}`), q)
		if err != nil || !maps.Equal(a.Probabilities, map[string]float64{"0": .9, "1": .1}) {
			t.Errorf("%s: %+v %v", keys, a, err)
		}
	}
	for _, keys := range []string{`{"0":0.1,"2":0.9}`, `{"01":1}`, `{"unknown":1}`} {
		if _, err := parseAnswer([]byte(`{"score":1,"probabilities":`+keys+`}`), q); err == nil {
			t.Errorf("accepted %s", keys)
		}
	}
}
func TestChoiceOptions(t *testing.T) {
	q := Choice(map[string]string{"a": "", "b": ""})
	for _, raw := range []string{`{"choice":"x","probabilities":{"a":1}}`, `{"choice":"a","probabilities":{"a":0.1,"x":0.9}}`, `{"choice":"a","scores":{"x":1},"confidence":1}`} {
		if _, err := parseAnswer([]byte(raw), q); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func reviewAnswer(context.Context, AdapterInput) (AdapterOutput, error) {
	return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul", Noul: .9}}}, nil
}
func TestFinalThresholds(t *testing.T) {
	e := Engine{Adapter: DefineAdapter(reviewAnswer)}
	reject := .85
	for _, accept := range []float64{.9, .8, math.NaN(), math.Inf(1), 1.1} {
		q := Noul("ok")
		q.Thresholds = &ThresholdsOverride{Accept: &accept}
		out, err := e.Decide(t.Context(), Request{Questions: Questions{"q": q}, Thresholds: &ThresholdsOverride{Reject: &reject}})
		if accept == .9 {
			if err != nil || out.Answers["q"].Thresholds != (Thresholds{.9, .85}) {
				t.Errorf("%+v %v", out.Answers, err)
			}
		} else if err == nil {
			t.Errorf("accepted %v", accept)
		}
	}
}
func TestChunkFields(t *testing.T) {
	calls := 0
	h := Engine{Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		calls++
		return reviewAnswer(ctx, in)
	})}.Handler()
	for _, chunk := range []string{`{"content":"x"}`, `{"id":null,"content":"x"}`, `{"id":"x"}`, `{"id":"x","content":null}`, `{"id":"x","content":""}`} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(`{"questions":{"q":{"type":"noul","instructions":"ok"}},"chunks":[`+chunk+`]}`)))
		if strings.Contains(chunk, `"content":""`) {
			if w.Code != 200 {
				t.Error(w.Body)
			}
		} else if w.Code != 422 || !strings.Contains(w.Body.String(), "validation_error") {
			t.Errorf("%s: %d", chunk, w.Code)
		}
	}
	if calls != 1 {
		t.Errorf("%d calls", calls)
	}
}
func TestHTMLTextBoundaries(t *testing.T) {
	s := `5 < 10 and 20 > 15<div title='a > b'><span title="a > b">hello</span><!-- > --><script>if (x<y) f()</script><STYLE>bad</STYLE><noscript>bad</noscript><br>&amp; &#65;</div>`
	if got := htmlText(s); got != "5 < 10 and 20 > 15\nhello\n& A" {
		t.Errorf("%q", got)
	}
}

type reviewStatus int

func (s reviewStatus) StatusCode() int { return int(s) }
func (s reviewStatus) Error() string   { return fmt.Sprint(int(s)) }
func TestCustomRetryLimit(t *testing.T) {
	for status, want := range map[reviewStatus]int{429: 3, 422: 1} {
		calls := 0
		a := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
			calls++
			return AdapterOutput{}, fmt.Errorf("model: %w", status)
		})
		if _, err := a.Decide(t.Context(), sample()); err == nil || calls != want {
			t.Errorf("%v: %d calls", status, calls)
		}
	}
}
func TestDirectAdapterContract(t *testing.T) {
	many := Questions{}
	for i := range 101 {
		many[fmt.Sprint(i)] = Noul("ok")
	}
	for _, qs := range []Questions{nil, many, {"": Noul("ok")}, {"q": Score([]string{"a", " "})}, {"q": Choice(map[string]string{"": "", "a": ""})}, {"q": {Type: "noul", Criteria: json.RawMessage(`{"true":"ok","bad":null}`)}}} {
		a := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
			t.Fatal("invalid input reached callback")
			return AdapterOutput{}, nil
		})
		if _, err := a.Decide(t.Context(), AdapterInput{Questions: qs}); err == nil {
			t.Error("accepted invalid questions")
		}
	}
	q := Score([]string{"a\x00", "b"}, "x\x7f")
	q.Thresholds = &ThresholdsOverride{}
	a := DefineAdapter(func(_ context.Context, in AdapterInput) (AdapterOutput, error) {
		got := in.Questions["q"]
		if in.State != "a " || got.Thresholds != nil || *got.Instructions != "x " || string(got.Criteria) != `["a ","b"]` {
			t.Errorf("%+v", in)
		}
		return AdapterOutput{}, nil
	})
	if _, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": q}, State: "a\x00"}); err == nil || !strings.Contains(err.Error(), "adapter protocol") {
		t.Error(err)
	}
}

type transientFailure struct{}

func (transientFailure) Error() string   { return "temporary failure" }
func (transientFailure) Retryable() bool { return true }

func TestCustomRetrySuccess(t *testing.T) {
	calls := 0
	a := DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		calls++
		if calls == 1 {
			return AdapterOutput{}, transientFailure{}
		}
		return reviewAnswer(ctx, in)
	})
	if _, err := a.Decide(t.Context(), sample()); err != nil || calls != 2 {
		t.Errorf("%d calls: %v", calls, err)
	}
}
