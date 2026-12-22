package decisioncontext

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInvalidAdapterAnswers(t *testing.T) {
	choice := Choice(map[string]string{"a": "", "b": ""})
	score := Score([]string{"low", "high"})
	assertRejected := func(q Question, a RawAnswer) {
		t.Helper()
		in := AdapterInput{Questions: Questions{"q": q}}
		out := AdapterOutput{Answers: map[string]RawAnswer{"q": a}}
		custom := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) { return out, nil })
		if _, err := custom.Decide(t.Context(), in); err == nil {
			t.Errorf("custom accepted %+v", a)
		}
		if data, err := json.Marshal(out); err == nil && a.Type != "noul" {
			base := mock(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) })
			if _, err := TypeSafeAdapter(AdapterConfig{BaseURL: base, APIKey: "test"}).Decide(t.Context(), in); err == nil {
				t.Errorf("builtin accepted %+v", a)
			}
		}
	}

	assertRejected(choice, RawAnswer{Type: "choice", Choice: "x", Probabilities: map[string]float64{"a": 1}})
	for _, v := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
		assertRejected(Noul("ok"), RawAnswer{Type: "noul", Noul: v})
		assertRejected(score, RawAnswer{Type: "score", Score: v, Probabilities: map[string]float64{"0": 1}})
	}
	for _, q := range []Question{choice, score} {
		key := "a"
		if q.Type == "score" {
			key = "0"
		}
		a := RawAnswer{Type: q.Type, Choice: "a"}
		assertRejected(q, a)
		for _, bad := range []string{"x", "01", "2"} {
			a.Probabilities = map[string]float64{bad: 1}
			assertRejected(q, a)
		}
		for _, v := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
			a.Probabilities = map[string]float64{key: v}
			assertRejected(q, a)
			a.Probabilities = map[string]float64{key: 1}
			a.Confidence = v
			assertRejected(q, a)
			a.Confidence = 0
		}
	}
}

func TestHTTPBudgetOmission(t *testing.T) {
	h := Engine{Adapter: DefineAdapter(reviewAnswer)}.Handler()
	for budget, status := range map[string]int{`{}`: 200, `{"maxChars":0}`: 422} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(`{"questions":{"q":{"type":"noul","instructions":"ok"}},"stateBudget":`+budget+"}")))
		if w.Code != status || status == 200 && !strings.Contains(w.Body.String(), `"maxChars":24000`) {
			t.Error(w.Code, w.Body)
		}
	}
}

func TestNullProbability(t *testing.T) {
	base := mock(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"answers":{"q":{"choice":"a","probabilities":{"a":null}}}}`)
	})
	a := TypeSafeAdapter(AdapterConfig{BaseURL: base, APIKey: "test"})
	if _, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": Choice(map[string]string{"a": "", "b": ""})}}); err == nil {
		t.Error("accepted null probability")
	}
}

type retryableTransportErr struct{}

func (retryableTransportErr) Error() string   { return "transient failure" }
func (retryableTransportErr) Retryable() bool { return true }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuiltinMaxRetriesZeroNoOuterRetry(t *testing.T) {
	attempts := 0
	zero := 0
	a := TypeSafeAdapter(AdapterConfig{
		RetryConfig: RetryConfig{MaxRetries: &zero},
		BaseURL:     "https://example.invalid",
		APIKey:      "test",
		Client: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				attempts++
				return nil, retryableTransportErr{}
			}),
		},
	})
	_, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": Noul("ok?")}})
	if err == nil || attempts != 1 {
		t.Fatalf("attempts=%d err=%v (want 1 attempt and error)", attempts, err)
	}
}
