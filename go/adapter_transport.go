package decisioncontext

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const maxErrorBodyBytes = 4096

type httpResponse struct {
	data       []byte
	statusCode int
}

func (c AdapterConfig) postJSON(ctx context.Context, endpoint string, body []byte) ([]byte, int, error) {
	resp, err := executeWithRetry(ctx, c.RetryConfig, func() (httpResponse, retryAttemptResult) {
		attemptCtx, cancel := context.WithTimeout(ctx, c.Timeout)
		defer cancel()

		res, attempt := c.postAttempt(attemptCtx, endpoint, body)
		return res, attempt
	})
	if err != nil {
		return nil, 0, err
	}
	return resp.data, resp.statusCode, nil
}

func (c AdapterConfig) postAttempt(ctx context.Context, endpoint string, body []byte) (httpResponse, retryAttemptResult) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return httpResponse{}, retryAttemptResult{err: err}
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.Client.Do(req)
	if err != nil {
		return httpResponse{}, retryAttemptResult{
			err:       err,
			retryable: isTransientTransportError(err),
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody := readLimitedUTF8(resp.Body, maxErrorBodyBytes)
		retryAfter, hasRetryAfter := parseRetryAfter(resp.Header, c.maxRetryAfter())
		adapterErr := &AdapterError{
			StatusCode: resp.StatusCode,
			Body:       errBody,
			RetryAfter: retryAfter,
		}
		return httpResponse{}, retryAttemptResult{
			err:           adapterErr,
			retryable:     retryableStatus(resp.StatusCode),
			retryAfter:    retryAfter,
			hasRetryAfter: hasRetryAfter,
		}
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return httpResponse{}, retryAttemptResult{
			err:       err,
			retryable: true,
		}
	}
	return httpResponse{data: data, statusCode: resp.StatusCode}, retryAttemptResult{}
}

func readLimitedUTF8(r io.Reader, limit int64) string {
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil && len(data) == 0 {
		return ""
	}
	data = trimTrailingPartialUTF8(data)
	return strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
}

func trimTrailingPartialUTF8(data []byte) []byte {
	start := max(0, len(data)-utf8.UTFMax)
	for i := len(data) - 1; i >= start; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				return data[:i]
			}
			break
		}
	}
	return data
}

func extractErrorDetail(body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &fields) != nil {
		return trimmed
	}

	if raw, ok := fields["error"]; ok {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &nested) == nil {
			if msg := strings.TrimSpace(nested.Message); msg != "" {
				return msg
			}
		}
	}
	if raw, ok := fields["errors"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			var firstObj struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(items[0], &firstObj) == nil {
				if msg := strings.TrimSpace(firstObj.Message); msg != "" {
					return msg
				}
			}
			var firstStr string
			if json.Unmarshal(items[0], &firstStr) == nil {
				if msg := strings.TrimSpace(firstStr); msg != "" {
					return msg
				}
			}
		}
	}
	for _, key := range []string{"message", "detail"} {
		if raw, ok := fields[key]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				if msg := strings.TrimSpace(s); msg != "" {
					return msg
				}
			}
		}
	}

	return trimmed
}
