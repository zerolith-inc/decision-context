package decisioncontext

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func retryableStatus(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		(status >= 500 && status <= 599)
}

func parseBoundedDuration(raw string, unit, maxWait time.Duration) (time.Duration, bool) {
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	if maxWait < 0 || val > float64(maxWait)/float64(unit) {
		return 0, false
	}
	d := time.Duration(val * float64(unit))
	if d < 0 || d > maxWait {
		return 0, false
	}
	return d, true
}

func parseRetryAfter(h http.Header, maxWait time.Duration) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}

	if rawMs := strings.TrimSpace(h.Get("Retry-After-Ms")); rawMs != "" {
		if d, ok := parseBoundedDuration(rawMs, time.Millisecond, maxWait); ok {
			return d, true
		}
	}

	if raw := strings.TrimSpace(h.Get("Retry-After")); raw != "" {
		if _, err := strconv.ParseFloat(raw, 64); err == nil {
			return parseBoundedDuration(raw, time.Second, maxWait)
		}
		if date, err := http.ParseTime(raw); err == nil {
			d := time.Until(date)
			if d >= 0 && d <= maxWait {
				return d, true
			}
		}
	}

	return 0, false
}
