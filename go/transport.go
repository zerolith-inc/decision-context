package decisioncontext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"time"
)

func retryDelay(h http.Header, attempt int) time.Duration {
	for _, k := range []string{"Retry-After-Ms", "Retry-After"} {
		s := h.Get(k)
		if s == "" {
			continue
		}
		n, err := strconv.ParseFloat(s, 64)
		if k == "Retry-After" {
			if err != nil {
				if date, e := http.ParseTime(s); e == nil {
					if d := time.Until(date); d >= 0 && d <= time.Minute {
						return d
					}
				}
			}
			n *= 1000
		}
		if err == nil && n >= 0 && n <= 60000 {
			return time.Duration(n * 1e6)
		}
	}
	exp := min(500<<min(attempt, 4), 5000)
	return time.Duration(math.Round(float64(exp)*(1-rand.Float64()*.25))) * time.Millisecond
}
func (c AdapterConfig) post(ctx context.Context, url string, b []byte) ([]byte, error) {
	retries := 2
	if c.MaxRetries != nil {
		retries = *c.MaxRetries
	}
	for attempt := 0; ; attempt++ {
		child, cancel := context.WithTimeout(ctx, c.Timeout)
		data, h, retry, err := c.attempt(child, url, b)
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !retry || attempt >= retries {
			return data, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryDelay(h, attempt)):
		}
	}
}
func (c AdapterConfig) attempt(ctx context.Context, url string, b []byte) ([]byte, http.Header, bool, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	if err != nil {
		return nil, nil, false, err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Client.Do(req)
	if err != nil {
		var n net.Error
		return nil, nil, errors.As(err, &n) || errors.Is(err, io.EOF), err
	}
	defer resp.Body.Close()
	s := resp.StatusCode
	if s < 200 || s >= 300 {
		return nil, resp.Header, retryableStatus(s), fmt.Errorf("model HTTP %d", s)
	}
	data, err := io.ReadAll(resp.Body)
	return data, resp.Header, err != nil, err
}

func retryableStatus(s int) bool { return s == 408 || s == 429 || s >= 500 && s <= 599 }
