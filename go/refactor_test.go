package decisioncontext

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cenkalti/backoff/v5"
)

func TestUpstreamErrorBodyExtraction(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		retryAfter string
		wantErr    string
		wantRetry  time.Duration
	}{
		{
			name:    "nested error.message",
			status:  401,
			body:    `{"error":{"message":"invalid api key"}}`,
			wantErr: "HTTP 401: invalid api key",
		},
		{
			name:    "errors array first message",
			status:  400,
			body:    `{"errors":[{"message":"bad input"},{"message":"second"}]}`,
			wantErr: "HTTP 400: bad input",
		},
		{
			name:    "top level message",
			status:  422,
			body:    `{"message":"unprocessable question"}`,
			wantErr: "HTTP 422: unprocessable question",
		},
		{
			name:    "detail field",
			status:  403,
			body:    `{"detail":"quota exceeded"}`,
			wantErr: "HTTP 403: quota exceeded",
		},
		{
			name:    "string error falls back to plain text",
			status:  400,
			body:    `{"error":"raw text error"}`,
			wantErr: `HTTP 400: {"error":"raw text error"}`,
		},
		{
			name:    "plain text trimmed",
			status:  500,
			body:    "  boom happened  \n",
			wantErr: "HTTP 500: boom happened",
		},
		{
			name:    "empty body",
			status:  503,
			body:    "   ",
			wantErr: "HTTP 503",
		},
		{
			name:       "retry after seconds",
			status:     429,
			body:       `{"message":"slow down"}`,
			retryAfter: "2",
			wantErr:    "HTTP 429: slow down",
			wantRetry:  2 * time.Second,
		},
	}

	zero := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := mock(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			_, err := TypeSafeAdapter(AdapterConfig{
				RetryConfig: RetryConfig{MaxRetries: &zero},
				BaseURL:     url,
				APIKey:      "test",
			}).Decide(t.Context(), sample())

			var perm *backoff.PermanentError
			if errors.As(err, &perm) {
				t.Fatalf("leaked PermanentError: %v", err)
			}
			var ra *backoff.RetryAfterError
			if errors.As(err, &ra) {
				t.Fatalf("leaked RetryAfterError: %v", err)
			}

			var ae *AdapterError
			if !errors.As(err, &ae) {
				t.Fatalf("expected *AdapterError, got %T: %v", err, err)
			}
			if ae.StatusCode != tc.status || ae.Error() != tc.wantErr || ae.RetryAfter != tc.wantRetry {
				t.Fatalf("got status=%d err=%q retry=%v, want status=%d err=%q retry=%v",
					ae.StatusCode, ae.Error(), ae.RetryAfter, tc.status, tc.wantErr, tc.wantRetry)
			}
		})
	}
}

func TestUpstreamErrorBodyUTF8Truncation(t *testing.T) {
	// 4095 ASCII bytes + a 3-byte UTF-8 rune splits across the 4096-byte boundary.
	raw := strings.Repeat("a", 4095) + "あtail"
	got := readLimitedUTF8(strings.NewReader(raw), maxErrorBodyBytes)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated body is invalid UTF-8")
	}
	if len(got) != 4095 {
		t.Fatalf("got len=%d want 4095", len(got))
	}
}

func TestCloudflareAdapterErrorsAndEscaping(t *testing.T) {
	t.Run("missing account id", func(t *testing.T) {
		t.Setenv("CLOUDFLARE_ACCOUNT_ID", "")
		_, err := CloudflareAdapter(CloudflareConfig{
			AdapterConfig: AdapterConfig{APIKey: "token"},
		}).Decide(t.Context(), sample())
		var structured *Error
		if !errors.As(err, &structured) || structured.Code != "missing_account_id" {
			t.Fatalf("got %v, want missing_account_id", err)
		}
	})

	t.Run("escape account id and keep slashes in model", func(t *testing.T) {
		var escapedPath string
		url := mock(t, func(w http.ResponseWriter, r *http.Request) {
			escapedPath = r.URL.EscapedPath()
			_, _ = fmt.Fprint(w, `{"success":true,"result":{"answers":{"q":{"noul":0.9}}}}`)
		})
		adapter := CloudflareAdapter(CloudflareConfig{
			AdapterConfig: AdapterConfig{BaseURL: url, Model: "@cf/typesafe/jev"},
			AccountID:     "acct/with space",
		})
		if _, err := adapter.Decide(t.Context(), sample()); err != nil {
			t.Fatal(err)
		}
		want := "/accounts/acct%2Fwith%20space/ai/run/@cf/typesafe/jev"
		if escapedPath != want {
			t.Fatalf("got path %q want %q", escapedPath, want)
		}
	})

	t.Run("success false returns AdapterError with joined messages", func(t *testing.T) {
		url := mock(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"success":false,"errors":[{"message":"bad model"},{"message":"rate limited"}]}`)
		})
		_, err := CloudflareAdapter(CloudflareConfig{
			AdapterConfig: AdapterConfig{BaseURL: url},
			AccountID:     "acct-1",
		}).Decide(t.Context(), sample())
		var ae *AdapterError
		if !errors.As(err, &ae) {
			t.Fatalf("expected *AdapterError, got %T: %v", err, err)
		}
		if ae.StatusCode != 200 || ae.Error() != "HTTP 200: bad model; rate limited" {
			t.Fatalf("got status=%d err=%q", ae.StatusCode, ae.Error())
		}
	})
}

func TestAPIKeyAndCustomBaseURL(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("TYPESAFE_BASE_URL", "")
	_, err := TypeSafeAdapter(AdapterConfig{}).Decide(t.Context(), sample())
	var structured *Error
	if !errors.As(err, &structured) || structured.Code != "missing_api_key" {
		t.Fatalf("got %v, want missing_api_key", err)
	}

	var gotAuth string
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"model":"local","answers":{"q":{"noul":0.8}}}`)
	})
	out, err := TypeSafeAdapter(AdapterConfig{BaseURL: url}).Decide(t.Context(), sample())
	if err != nil {
		t.Fatalf("custom BaseURL without APIKey should succeed: %v", err)
	}
	if gotAuth != "" || out.Model != "local" {
		t.Fatalf("auth=%q model=%q", gotAuth, out.Model)
	}

	_, err = SystemOneAdapter(AdapterConfig{}).Decide(t.Context(), sample())
	if !errors.As(err, &structured) || structured.Code != "missing_base_url" {
		t.Fatalf("got %v, want missing_base_url", err)
	}
}

func TestUsageNormalization(t *testing.T) {
	cases := []struct {
		name    string
		usage   string
		wantIn  *int
		wantOut *int
	}{
		{"camelCase", `{"inputTokens":12,"outputTokens":3}`, intPtr(12), intPtr(3)},
		{"snake_case", `{"input_tokens":0,"output_tokens":7}`, intPtr(0), intPtr(7)},
		{"openai_style", `{"prompt_tokens":20,"completion_tokens":5}`, intPtr(20), intPtr(5)},
		{"empty_object", `{}`, nil, nil},
		{"null", `null`, nil, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := mock(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"answers":{"q":{"noul":0.5}},"usage":%s}`, tc.usage)
			})
			out, err := SystemOneAdapter(AdapterConfig{BaseURL: url, Model: "m"}).Decide(t.Context(), sample())
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantIn == nil && tc.wantOut == nil {
				if out.Usage != nil {
					t.Fatalf("got usage=%+v want nil", out.Usage)
				}
				return
			}
			if out.Usage == nil || out.Usage.InputTokens == nil || out.Usage.OutputTokens == nil {
				t.Fatalf("got usage=%+v", out.Usage)
			}
			if *out.Usage.InputTokens != *tc.wantIn || *out.Usage.OutputTokens != *tc.wantOut {
				t.Fatalf("got (%d,%d) want (%d,%d)", *out.Usage.InputTokens, *out.Usage.OutputTokens, *tc.wantIn, *tc.wantOut)
			}
		})
	}
}

func TestStage2CalibratedAggregation(t *testing.T) {
	cases := []struct {
		name       string
		reEvaluate string
		stage1Cal  bool
		stage2Cal  bool
		stage1Q1   float64
		stage1Q2   float64
		wantCal    bool
	}{
		{"partial_unresolved_both_true", "unresolved", true, true, 0.9, 0.5, true},
		{"partial_unresolved_stage1_false", "unresolved", false, true, 0.9, 0.5, false},
		{"partial_unresolved_stage2_false", "unresolved", true, false, 0.9, 0.5, false},
		{"all_unresolved_takes_stage2", "unresolved", false, true, 0.5, 0.5, true},
		{"reEvaluate_all_takes_stage2", "all", false, true, 0.9, 0.5, true},
		{"reEvaluate_all_takes_stage2_false", "all", true, false, 0.9, 0.5, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := 0
			e := Engine{
				Escalation: EscalationConfig{
					EscalateProviders: []Provider{InlineProvider(map[string]string{"extra": "info"})},
					ReEvaluate:        tc.reEvaluate,
				},
				Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
					call++
					if call == 1 {
						return AdapterOutput{
							Calibrated: tc.stage1Cal,
							Answers: map[string]RawAnswer{
								"q1": {Type: "noul", Noul: tc.stage1Q1},
								"q2": {Type: "noul", Noul: tc.stage1Q2},
							},
						}, nil
					}
					answers := make(map[string]RawAnswer, len(in.Questions))
					for name := range in.Questions {
						answers[name] = RawAnswer{Type: "noul", Noul: 0.95}
					}
					return AdapterOutput{Calibrated: tc.stage2Cal, Answers: answers}, nil
				}),
			}
			resp, err := e.Decide(t.Context(), Request{
				Questions: Questions{"q1": Noul("q1"), "q2": Noul("q2")},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !resp.Metadata.Escalated || resp.Calibrated != tc.wantCal {
				t.Fatalf("escalated=%v calibrated=%v want %v", resp.Metadata.Escalated, resp.Calibrated, tc.wantCal)
			}
		})
	}
}

func TestCustomRetryConfigAndRetryAfterMs(t *testing.T) {
	retries := 1
	jitter := 0.0
	calls := 0
	a := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
		calls++
		return AdapterOutput{}, &AdapterError{StatusCode: 429, Body: "limited", RetryAfter: 5 * time.Millisecond}
	}, RetryConfig{
		MaxRetries:     &retries,
		BackoffInitial: 5 * time.Millisecond,
		BackoffMax:     10 * time.Millisecond,
		BackoffJitter:  &jitter,
		MaxRetryAfter:  50 * time.Millisecond,
	})
	_, err := a.Decide(t.Context(), sample())
	var ae *AdapterError
	if !errors.As(err, &ae) || calls != 2 {
		t.Fatalf("calls=%d err=%T:%v", calls, err, err)
	}

	h := http.Header{}
	h.Set("Retry-After-Ms", "25")
	h.Set("Retry-After", "10")
	if d, ok := parseRetryAfter(h, time.Minute); !ok || d != 25*time.Millisecond {
		t.Fatalf("got d=%v ok=%v want 25ms", d, ok)
	}
	// Over-limit Retry-After-Ms falls through to valid Retry-After.
	h.Set("Retry-After-Ms", "120000")
	if d, ok := parseRetryAfter(h, time.Minute); !ok || d != 10*time.Second {
		t.Fatalf("got d=%v ok=%v want 10s fallback", d, ok)
	}
	h.Del("Retry-After")
	if _, ok := parseRetryAfter(h, time.Minute); ok {
		t.Fatal("expected over-limit retry-after-ms with no fallback to be rejected")
	}

	// Non-retryable PermanentError is unwrapped cleanly.
	_, err = DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) {
		return AdapterOutput{}, errors.New("fatal")
	}, RetryConfig{MaxRetries: &retries}).Decide(t.Context(), sample())
	var perm *backoff.PermanentError
	if errors.As(err, &perm) {
		t.Fatalf("leaked PermanentError: %v", err)
	}
}

func TestHandlerDoesNotLeakUpstreamBody(t *testing.T) {
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":{"message":"sk-super-secret"}}`)
	})
	zero := 0
	h := Engine{
		Adapter: TypeSafeAdapter(AdapterConfig{
			RetryConfig: RetryConfig{MaxRetries: &zero},
			BaseURL:     url,
			APIKey:      "sk-super-secret",
		}),
	}.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(`{"questions":{"q":{"type":"noul","instructions":"x"}}}`)))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("got status %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-super-secret") || !strings.Contains(w.Body.String(), `"upstream_error"`) {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
}

func intPtr(v int) *int {
	return &v
}
