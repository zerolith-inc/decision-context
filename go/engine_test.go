package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sample() AdapterInput {
	return AdapterInput{Questions: Questions{"q": Noul("valid?")}, State: "ok"}
}

func mock(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestAdapters(t *testing.T) {
	systemOne := map[string]func(AdapterConfig) Adapter{
		"systemone":  SystemOneAdapter,
		"typesafe":   TypeSafeAdapter,
		"openrouter": OpenRouterAdapter,
		"orcarouter": OrcaRouterAdapter,
		"vercel":     VercelAdapter,
	}

	for name, newAdapter := range systemOne {
		t.Run(name, func(t *testing.T) {
			var count atomic.Int32
			url := mock(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer key" || r.Method != http.MethodPost {
					t.Errorf("unexpected request: %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if count.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				fmt.Fprint(w, `{"model":"test-model","answers":{"q":{"noul":1.2}}}`)
			})

			out, err := newAdapter(AdapterConfig{APIKey: "key", Model: "test-model", BaseURL: url + "/"}).Decide(t.Context(), sample())
			if err != nil || count.Load() != 2 || !out.Calibrated {
				t.Fatalf("err=%v count=%d out=%+v", err, count.Load(), out)
			}
			check(t, out.Answers["q"].Noul, 1)
		})
	}

	t.Run("cloudflare", func(t *testing.T) {
		var count atomic.Int32
		url := mock(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/accounts/acct-1/ai/run/@cf/typesafe/jev" || r.Header.Get("Authorization") != "Bearer key" || r.Method != http.MethodPost {
				t.Errorf("unexpected request: %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
			}
			if count.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"success":true,"result":{"answers":{"q":{"noul":1.2}}}}`)
		})

		adapter := CloudflareAdapter(CloudflareConfig{
			AdapterConfig: AdapterConfig{APIKey: "key", BaseURL: url + "/"},
			AccountID:     "acct-1",
		})
		out, err := adapter.Decide(t.Context(), sample())
		if err != nil || count.Load() != 2 || !out.Calibrated {
			t.Fatalf("err=%v count=%d out=%+v", err, count.Load(), out)
		}
		check(t, out.Answers["q"].Noul, 1)
	})
}

func TestNormalize(t *testing.T) {
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"answers":{"a":{"refusal":true},"b":{"choice":"x","scores":{"x":0.7,"y":0.3}},"c":{"score":0.8,"probabilities":{"low":0.2,"high":0.8}}}}`)
	})
	a := TypeSafeAdapter(AdapterConfig{BaseURL: url + "/v1/systemone", APIKey: "key"})
	out, err := a.Decide(t.Context(), AdapterInput{
		Questions: Questions{
			"a": Noul("x"),
			"b": Choice(map[string]string{"x": "", "y": ""}),
			"c": Score([]string{"low", "high"}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	check(t, out.Answers["a"].Type, "refusal")
	check(t, out.Answers["b"].Confidence, .7)
	check(t, out.Answers["c"].Probabilities, map[string]float64{"0": .2, "1": .8})
}

func TestCancellation(t *testing.T) {
	signal := make(chan struct{}, 1)
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow/v1/systemone" {
			time.Sleep(50 * time.Millisecond)
			return
		}
		signal <- struct{}{}
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	zero := 0
	_, err := TypeSafeAdapter(AdapterConfig{
		RetryConfig: RetryConfig{MaxRetries: &zero},
		BaseURL:     url + "/slow",
		APIKey:      "k",
		Timeout:     10 * time.Millisecond,
	}).Decide(t.Context(), sample())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-signal:
			time.Sleep(10 * time.Millisecond)
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err = TypeSafeAdapter(AdapterConfig{BaseURL: url, APIKey: "k"}).Decide(ctx, sample())
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestEngine(t *testing.T) {
	ready := make(chan struct{})
	var trace DecisionTrace
	e := Engine{
		TraceSink: func(d DecisionTrace) { trace = d },
		Providers: []Provider{
			NewProvider(ProviderConfig{Name: "first", Required: true}, func(ctx context.Context, input any) ([]ContextChunk, error) {
				select {
				case <-ready:
					return []ContextChunk{{ID: "a"}}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}),
			NewProvider(ProviderConfig{Name: "second"}, func(context.Context, any) ([]ContextChunk, error) {
				close(ready)
				return []ContextChunk{{ID: "b"}}, nil
			}),
			NewProvider(ProviderConfig{Name: "slow", Timeout: time.Millisecond}, func(ctx context.Context, _ any) ([]ContextChunk, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}),
			InlineProvider(map[string]any{"c": "hi\x01"}),
		},
		Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
			if in.Questions["q"].Thresholds != nil || !strings.HasSuffix(in.State, "hi ") {
				t.Error(in)
			}
			return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul"}}}, nil
		}),
	}
	q := Noul("ok")
	q.Thresholds = &ThresholdsOverride{}
	req := Request{Questions: Questions{"q": q}}
	out, err := e.Decide(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	check(t, out.Metadata.StateStats.IncludedChunks, []string{"a", "b", "c"})
	check(t, out.Metadata.Warnings[0].Code, "timeout")
	b, _ := json.Marshal(trace)
	if strings.Contains(string(b), `"state":`) {
		t.Fatal(string(b))
	}
	e.Providers = e.Providers[3:]
	e.IncludeRawStateInTrace = true
	if _, err = e.Decide(t.Context(), req); err != nil || trace.State == nil {
		t.Fatal(err)
	}
}

func TestHandler(t *testing.T) {
	const valid = `{"questions":{"q":{"type":"noul","instructions":"x"}},"chunks":[{"id":"a","content":"b"}]}`
	cases := []struct {
		wantStatus int
		wantCode   string
		method     string
		path       string
		body       string
		provider   Provider
	}{
		{200, "", "POST", "/v1/decisions", valid, nil},
		{400, "invalid_json", "POST", "/v1/decisions", "{", nil},
		{404, "not_found", "POST", "/", valid, nil},
		{405, "method_not_allowed", "GET", "/v1/decisions", valid, nil},
		{413, "body_too_large", "POST", "/v1/decisions", strings.Repeat(" ", (4<<20)+1), nil},
		{422, "validation_error", "POST", "/v1/decisions", "{}", nil},
		{422, "validation_error", "POST", "/v1/decisions", `{"questions":"bad"}`, nil},
		{502, "upstream_error", "POST", "/v1/decisions", valid, NewProvider(ProviderConfig{Name: "x", Required: true}, func(context.Context, any) ([]ContextChunk, error) {
			return nil, errors.New("secret-api-key-leak")
		})},
		{504, "timeout", "POST", "/v1/decisions", valid, NewProvider(ProviderConfig{Name: "x", Required: true}, func(context.Context, any) ([]ContextChunk, error) {
			return nil, context.DeadlineExceeded
		})},
	}

	for _, tc := range cases {
		e := Engine{
			Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
				return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul"}}}, nil
			}),
		}
		if tc.provider != nil {
			e.Providers = []Provider{tc.provider}
		}
		w := httptest.NewRecorder()
		e.Handler().ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.wantStatus {
			t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
		}
		if tc.wantStatus == 405 && w.Header().Get("Allow") != "POST" {
			t.Fatalf("missing Allow: POST header")
		}
		if tc.wantCode == "" {
			continue
		}
		var payload struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid error JSON: %v body=%s", err, w.Body.String())
		}
		if payload.Error.Code != tc.wantCode || strings.TrimSpace(payload.Error.Message) == "" {
			t.Fatalf("got error=%+v want code=%q", payload.Error, tc.wantCode)
		}
		if strings.Contains(payload.Error.Message, "secret-api-key-leak") {
			t.Fatalf("leaked secret in error message: %q", payload.Error.Message)
		}
	}
}

func TestValidation(t *testing.T) {
	for _, q := range []Question{
		Noul(" "),
		Choice(map[string]string{"a": ""}),
		Score([]string{"a", " "}),
		Score(slices.Repeat([]string{"x"}, 11)),
	} {
		_, err := (Engine{}).Decide(t.Context(), Request{Questions: Questions{"x": q}})
		if err == nil || !strings.Contains(err.Error(), "invalid_questions") {
			t.Fatal(q, err)
		}
	}
}

func TestDirectAdapterValidation(t *testing.T) {
	calls := 0
	a := DefineAdapter(func(_ context.Context, in AdapterInput) (AdapterOutput, error) {
		calls++
		if in.Questions["q"].Thresholds != nil || in.State != "a b" {
			t.Error("unsanitized adapter input")
		}
		return AdapterOutput{}, nil
	})
	if _, err := a.Decide(t.Context(), AdapterInput{}); err == nil || calls != 0 {
		t.Error("invalid batch reached adapter")
	}
	in := sample()
	in.State = "a\x00b"
	q := in.Questions["q"]
	q.Thresholds = &ThresholdsOverride{}
	in.Questions["q"] = q
	if _, err := a.Decide(t.Context(), in); err == nil || calls != 1 {
		t.Error("missing answer")
	}
}
