package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rawCustomAdapter struct {
	fn func(context.Context, AdapterInput) (AdapterOutput, error)
}

func (a rawCustomAdapter) Decide(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
	return a.fn(ctx, in)
}

func TestDirectCustomAdapterThroughEngine(t *testing.T) {
	t.Run("sanitizes input, strips thresholds, and rejects missing answer without false rejection", func(t *testing.T) {
		traceCalled := false
		q := Noul("ok\x00?")
		q.Thresholds = &ThresholdsOverride{}
		e := Engine{
			TraceSink: func(DecisionTrace) { traceCalled = true },
			Providers: []Provider{InlineProvider([]ContextChunk{{ID: "c1", Content: "x\x00y"}})},
			Adapter: rawCustomAdapter{fn: func(_ context.Context, in AdapterInput) (AdapterOutput, error) {
				got := in.Questions["q"]
				if strings.ContainsRune(in.State, '\x00') || !strings.Contains(in.State, "x y") {
					t.Errorf("unsanitized state passed to raw adapter: %q", in.State)
				}
				if got.Thresholds != nil || *got.Instructions != "ok ?" {
					t.Errorf("unsanitized question passed to raw adapter: %+v", got)
				}
				return AdapterOutput{}, nil
			}},
		}
		if _, err := e.Decide(t.Context(), Request{Questions: Questions{"q": q}}); err == nil || !strings.Contains(err.Error(), "adapter protocol") {
			t.Fatalf("expected adapter protocol error, got %v", err)
		}
		if traceCalled {
			t.Fatal("trace emitted on missing answer")
		}
	})

	t.Run("post-call context cancellation fails without emitting trace", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		traceCalled := false
		e := Engine{
			TraceSink: func(DecisionTrace) { traceCalled = true },
			Adapter: rawCustomAdapter{fn: func(_ context.Context, _ AdapterInput) (AdapterOutput, error) {
				cancel()
				return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul", Noul: 0.9}}}, nil
			}},
		}
		if _, err := e.Decide(ctx, Request{Questions: Questions{"q": Noul("ok?")}}); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		if traceCalled {
			t.Fatal("trace emitted after cancellation")
		}
	})

	t.Run("retries transient errors on raw custom adapter without double-retrying wrapped adapters", func(t *testing.T) {
		var rawCalls atomic.Int32
		e := Engine{
			Adapter: rawCustomAdapter{fn: func(_ context.Context, _ AdapterInput) (AdapterOutput, error) {
				if rawCalls.Add(1) == 1 {
					return AdapterOutput{}, &AdapterError{StatusCode: http.StatusTooManyRequests, RetryAfter: time.Millisecond}
				}
				return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul", Noul: 0.9}}}, nil
			}},
		}
		if _, err := e.Decide(t.Context(), Request{Questions: Questions{"q": Noul("ok?")}}); err != nil || rawCalls.Load() != 2 {
			t.Fatalf("raw adapter calls=%d err=%v (want 2, nil)", rawCalls.Load(), err)
		}

		// Wrapped built-in adapter with MaxRetries=0 must execute exactly once.
		var wrappedCalls atomic.Int32
		zero := 0
		base := mock(t, func(w http.ResponseWriter, r *http.Request) {
			wrappedCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		eWrapped := Engine{
			Adapter: TypeSafeAdapter(AdapterConfig{
				RetryConfig: RetryConfig{MaxRetries: &zero},
				BaseURL:     base,
				APIKey:      "test",
			}),
		}
		if _, err := eWrapped.Decide(t.Context(), Request{Questions: Questions{"q": Noul("ok?")}}); err == nil || wrappedCalls.Load() != 1 {
			t.Fatalf("wrapped builtin calls=%d err=%v (want 1, err)", wrappedCalls.Load(), err)
		}

		// DefineAdapter with MaxRetries=0 must execute exactly once.
		var defCalls atomic.Int32
		eDef := Engine{
			Adapter: DefineAdapter(func(_ context.Context, _ AdapterInput) (AdapterOutput, error) {
				defCalls.Add(1)
				return AdapterOutput{}, &AdapterError{StatusCode: http.StatusServiceUnavailable}
			}, RetryConfig{MaxRetries: &zero}),
		}
		if _, err := eDef.Decide(t.Context(), Request{Questions: Questions{"q": Noul("ok?")}}); err == nil || defCalls.Load() != 1 {
			t.Fatalf("DefineAdapter calls=%d err=%v (want 1, err)", defCalls.Load(), err)
		}
	})
}

func TestHTTPHandlerErrorClassificationAndNilErr(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantMsg    string
		forbid     string
	}{
		{
			name:       "nil Err on invalid_model does not panic",
			err:        &Error{Code: "invalid_model", Err: nil},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "validation_error",
			wantMsg:    "invalid_model",
		},
		{
			name:       "typed nil *Error does not panic",
			err:        (*Error)(nil),
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
		},
		{
			name:       "missing_api_key returns 502 without leaking secret",
			err:        &Error{Code: "missing_api_key", Err: errors.New("sk-secret")},
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
			forbid:     "sk-secret",
		},
		{
			name:       "missing_account_id returns 502",
			err:        &Error{Code: "missing_account_id", Err: errors.New("missing acct")},
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
		},
		{
			name:       "missing_model returns 502",
			err:        &Error{Code: "missing_model", Err: errors.New("missing model")},
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
		},
		{
			name:       "invalid_base_url returns 502 not 422",
			err:        &Error{Code: "invalid_base_url", Err: errors.New("https://user:pass@secret.internal")},
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
			forbid:     "pass@secret",
		},
		{
			name:       "AdapterError 502 does not leak body",
			err:        &AdapterError{StatusCode: http.StatusBadGateway, Body: `{"error":{"message":"sk-leak"}}`},
			wantStatus: http.StatusBadGateway,
			wantCode:   "upstream_error",
			forbid:     "sk-leak",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err != nil {
				// Ensure Error() itself does not panic on nil Err.
				var se *Error
				if errors.As(tc.err, &se) && se != nil {
					_ = se.Error()
				}
			}
			h := Engine{
				Adapter: DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
					return AdapterOutput{}, tc.err
				}),
			}.Handler()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(`{"questions":{"q":{"type":"noul","instructions":"x"}}}`)))
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("invalid json: %v body=%s", err, w.Body.String())
			}
			if payload.Error.Code != tc.wantCode || strings.TrimSpace(payload.Error.Message) == "" {
				t.Fatalf("got %+v want code=%q", payload.Error, tc.wantCode)
			}
			if tc.wantMsg != "" && payload.Error.Message != tc.wantMsg {
				t.Fatalf("got message=%q want=%q", payload.Error.Message, tc.wantMsg)
			}
			if tc.forbid != "" && strings.Contains(w.Body.String(), tc.forbid) {
				t.Fatalf("leaked %q in %s", tc.forbid, w.Body.String())
			}
		})
	}
}

func TestRetryBackoffAndOverflow(t *testing.T) {
	t.Run("caps initial at max and disables jitter when zero", func(t *testing.T) {
		zero := 0.0
		bo := newRetryBackOff(RetryConfig{
			BackoffInitial: 500 * time.Millisecond,
			BackoffMax:     100 * time.Millisecond,
			BackoffJitter:  &zero,
		})
		for i := range 5 {
			if got := bo.NextBackOff(); got != 100*time.Millisecond {
				t.Fatalf("step %d: got %v want 100ms", i, got)
			}
		}
	})

	t.Run("downward-only jitter never exceeds max and stays in lower bound", func(t *testing.T) {
		jitter := 0.25
		bo := newRetryBackOff(RetryConfig{
			BackoffInitial: 100 * time.Millisecond,
			BackoffMax:     150 * time.Millisecond,
			BackoffJitter:  &jitter,
		})
		// Force maximum jitter reduction.
		bo.randFloat = func() float64 { return 0.999999 }
		d1 := bo.NextBackOff()
		if d1 < 75*time.Millisecond || d1 > 100*time.Millisecond {
			t.Fatalf("d1=%v outside [75ms, 100ms]", d1)
		}
		d2 := bo.NextBackOff()
		if d2 < 112500*time.Microsecond || d2 > 150*time.Millisecond {
			t.Fatalf("d2=%v outside [112.5ms, 150ms]", d2)
		}
		// Force zero reduction.
		bo.randFloat = func() float64 { return 0 }
		if d3 := bo.NextBackOff(); d3 != 150*time.Millisecond {
			t.Fatalf("d3=%v want 150ms", d3)
		}
	})

	t.Run("Retry-After does not reset exponential attempt counter", func(t *testing.T) {
		zero := 0.0
		retries := 2
		var times []time.Time
		_, err := executeWithRetry(t.Context(), RetryConfig{
			MaxRetries:     &retries,
			BackoffInitial: 20 * time.Millisecond,
			BackoffMax:     100 * time.Millisecond,
			BackoffJitter:  &zero,
		}, func() (struct{}, retryAttemptResult) {
			times = append(times, time.Now())
			if len(times) == 1 {
				return struct{}{}, retryAttemptResult{
					err:           &AdapterError{StatusCode: 429, RetryAfter: time.Millisecond},
					retryable:     true,
					retryAfter:    time.Millisecond,
					hasRetryAfter: true,
				}
			}
			return struct{}{}, retryAttemptResult{
				err:       &AdapterError{StatusCode: 429},
				retryable: true,
			}
		})
		if err == nil || len(times) != 3 {
			t.Fatalf("calls=%d err=%v", len(times), err)
		}
		// Attempt 1 -> 2 used Retry-After (~1ms). Attempt 2 -> 3 must use 2*initial (~40ms), not initial (20ms).
		secondGap := times[2].Sub(times[1])
		if secondGap < 35*time.Millisecond {
			t.Fatalf("secondGap=%v, expected >= 35ms (Retry-After reset backoff counter)", secondGap)
		}
	})

	t.Run("huge numeric Retry-After and Retry-After-Ms do not overflow", func(t *testing.T) {
		for _, hdr := range []struct{ key, val string }{
			{"Retry-After-Ms", "1e30"},
			{"Retry-After-Ms", "99999999999999999999"},
			{"Retry-After-Ms", "-5"},
			{"Retry-After", "1e30"},
			{"Retry-After", "99999999999999999999"},
			{"Retry-After", "-5"},
		} {
			h := http.Header{}
			h.Set(hdr.key, hdr.val)
			if d, ok := parseRetryAfter(h, time.Minute); ok {
				t.Fatalf("%s=%q accepted as d=%v", hdr.key, hdr.val, d)
			}
		}
	})
}

func TestDefaultBaseURLWithSystemOneSuffixRequiresAPIKey(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("TYPESAFE_BASE_URL", "")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_AI_GATEWAY_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("ORCAROUTER_API_KEY", "")

	cases := []struct {
		name    string
		factory func(AdapterConfig) Adapter
		baseURL string
	}{
		{"typesafe exact suffix", TypeSafeAdapter, "https://api.typesafe.ai/v1/systemone"},
		{"typesafe trailing slash", TypeSafeAdapter, "https://api.typesafe.ai/v1/systemone/"},
		{"vercel exact suffix", VercelAdapter, "https://ai-gateway.vercel.sh/typesafe/v1/systemone"},
		{"openrouter exact suffix", OpenRouterAdapter, "https://openrouter.ai/api/v1/systemone"},
		{"orcarouter exact suffix", OrcaRouterAdapter, "https://api.orcarouter.ai/v1/systemone"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.factory(AdapterConfig{BaseURL: tc.baseURL}).Decide(t.Context(), sample())
			var structured *Error
			if !errors.As(err, &structured) || structured.Code != "missing_api_key" {
				t.Fatalf("got %v, want missing_api_key", err)
			}
		})
	}
}

func TestDefineAdapterRetriesTransientErrors(t *testing.T) {
	fast := RetryConfig{BackoffInitial: time.Millisecond, BackoffMax: 2 * time.Millisecond}
	cases := []struct {
		name      string
		err       error
		wantCalls int
	}{
		{"context.DeadlineExceeded", context.DeadlineExceeded, 2},
		{"url.Error wrapping DeadlineExceeded", &url.Error{Op: "Post", URL: "https://example.invalid", Err: context.DeadlineExceeded}, 2},
		{"net.OpError timeout", &net.OpError{Op: "read", Net: "tcp", Err: context.DeadlineExceeded}, 2},
		{"io.EOF", io.EOF, 2},
		{"url.Error wrapping context.Canceled not retried", &url.Error{Op: "Post", URL: "https://example.invalid", Err: context.Canceled}, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a := DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
				calls++
				if calls == 1 {
					return AdapterOutput{}, tc.err
				}
				return reviewAnswer(ctx, in)
			}, fast)
			_, err := a.Decide(t.Context(), sample())
			if tc.wantCalls == 2 && (err != nil || calls != 2) {
				t.Fatalf("calls=%d err=%v (want 2, nil)", calls, err)
			}
			if tc.wantCalls == 1 && (err == nil || calls != 1) {
				t.Fatalf("calls=%d err=%v (want 1, err)", calls, err)
			}
		})
	}
}

func TestRound2ReviewRegressions(t *testing.T) {
	t.Run("typed-nil *AdapterError does not panic in retry classifier", func(t *testing.T) {
		a := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
			var err *AdapterError
			return AdapterOutput{}, err
		})
		_, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": Noul("ok?")}})
		if err == nil {
			t.Fatal("expected typed-nil error to be returned")
		}
	})

	t.Run("normalizeUsage ignores lower-priority alias type mismatch", func(t *testing.T) {
		usage := normalizeUsage(json.RawMessage(`{"inputTokens":10,"outputTokens":3,"prompt_tokens":"10"}`))
		if usage == nil || usage.InputTokens == nil || *usage.InputTokens != 10 || usage.OutputTokens == nil || *usage.OutputTokens != 3 {
			t.Fatalf("got %+v, want input=10 output=3", usage)
		}
	})

	t.Run("extractErrorDetail handles structured detail alongside error.message", func(t *testing.T) {
		got := (&AdapterError{
			StatusCode: 422,
			Body:       `{"error":{"message":"invalid model"},"detail":[{"field":"model"}]}`,
		}).Error()
		if got != "HTTP 422: invalid model" {
			t.Fatalf("got %q want %q", got, "HTTP 422: invalid model")
		}
	})
}
