package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type HandlerOption func(*string)

func WithPath(path string) HandlerOption { return func(p *string) { *p = path } }
func (e Engine) Handler(opts ...HandlerOption) http.Handler {
	path := "/v1/decisions"
	for _, opt := range opts {
		opt(&path)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		fail := func(status int, code, msg string) {
			w.WriteHeader(status)
			_ = enc.Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
		}
		if r.URL.Path != path {
			fail(404, "not_found", "unknown path")
			return
		}
		if r.Method != "POST" {
			w.Header().Set("Allow", "POST")
			fail(405, "method_not_allowed", "expected POST")
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			fail(413, "body_too_large", "body exceeds 4 MiB")
			return
		}
		if err != nil || !json.Valid(b) {
			fail(400, "invalid_json", "invalid JSON")
			return
		}
		var req Request
		if json.Unmarshal(b, &req) != nil {
			fail(422, "invalid_request", "invalid request fields")
			return
		}
		out, err := e.Decide(r.Context(), req)
		if err != nil {
			status, code := 502, "upstream_error"
			var detail *Error
			if errors.As(err, &detail) {
				code = detail.Code
				if strings.HasPrefix(code, "invalid_") {
					status = 422
				}
			}
			if errors.Is(err, context.DeadlineExceeded) {
				status = 504
				code = "timeout"
			}
			fail(status, code, http.StatusText(status))
			return
		}
		_ = enc.Encode(out)
	})
}
