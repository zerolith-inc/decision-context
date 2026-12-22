package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const maxRequestBodyBytes = 4 << 20

// HandlerOption configures Engine.Handler.
type HandlerOption func(*string)

// WithPath overrides the default /v1/decisions route path.
func WithPath(path string) HandlerOption {
	return func(p *string) {
		*p = path
	}
}

// Handler returns an http.Handler serving POST /v1/decisions.
func (e Engine) Handler(opts ...HandlerOption) http.Handler {
	path := "/v1/decisions"
	for _, opt := range opts {
		opt(&path)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		writeError := func(status int, code, msg string) {
			w.WriteHeader(status)
			_ = enc.Encode(map[string]any{
				"error": map[string]string{
					"code":    code,
					"message": msg,
				},
			})
		}

		if r.URL.Path != path {
			writeError(http.StatusNotFound, "not_found", "unknown path")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed; expected POST")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds 4 MiB")
			return
		}
		if err != nil || !json.Valid(body) {
			writeError(http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
			return
		}

		var payload struct {
			Request
			StateBudget struct {
				MaxChars *int `json:"maxChars"`
			} `json:"stateBudget"`
			Chunks []struct {
				ID       *string           `json:"id"`
				Content  *string           `json:"content"`
				Metadata map[string]string `json:"metadata"`
				Priority *int32            `json:"priority"`
			} `json:"chunks"`
		}
		if json.Unmarshal(body, &payload) != nil {
			writeError(http.StatusUnprocessableEntity, "validation_error", "request fields have invalid types or structure")
			return
		}
		if maxChars := payload.StateBudget.MaxChars; maxChars != nil {
			payload.Request.StateBudget = &StateBudget{MaxChars: *maxChars}
		}
		for _, chunk := range payload.Chunks {
			if chunk.ID == nil || chunk.Content == nil {
				writeError(http.StatusUnprocessableEntity, "validation_error", "chunk id and content must be strings")
				return
			}
			payload.Request.Chunks = append(payload.Request.Chunks, ContextChunk{
				ID:       *chunk.ID,
				Content:  *chunk.Content,
				Metadata: chunk.Metadata,
				Priority: chunk.Priority,
			})
		}

		resp, err := e.Decide(r.Context(), payload.Request)
		if err != nil {
			status, code, msg := classifyHandlerError(err)
			writeError(status, code, msg)
			return
		}

		_ = enc.Encode(resp)
	})
}

func classifyHandlerError(err error) (int, string, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "timeout", "request timed out"
	}

	var structured *Error
	if errors.As(err, &structured) && structured != nil {
		switch structured.Code {
		case "missing_api_key", "missing_account_id", "missing_model", "missing_base_url", "invalid_base_url":
			return http.StatusBadGateway, "upstream_error", "upstream adapter configuration error"
		case "required_provider_failed":
			return http.StatusBadGateway, "upstream_error", "required context provider failed"
		}
		if strings.HasPrefix(structured.Code, "invalid_") {
			msg := structured.Code
			if structured.Err != nil && strings.TrimSpace(structured.Err.Error()) != "" {
				msg = structured.Err.Error()
			}
			if msg == "" {
				msg = http.StatusText(http.StatusUnprocessableEntity)
			}
			return http.StatusUnprocessableEntity, "validation_error", msg
		}
	}

	var adapterErr *AdapterError
	if errors.As(err, &adapterErr) {
		return http.StatusBadGateway, "upstream_error", fmt.Sprintf("upstream model returned HTTP %d", adapterErr.StatusCode)
	}

	return http.StatusBadGateway, "upstream_error", "upstream decision request failed"
}
