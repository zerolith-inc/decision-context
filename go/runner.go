package decisioncontext

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

type fetchResult struct {
	chunks []ContextChunk
	err    error
}

// Bound even a provider that does not observe ctx cancellation.
func fetchWithContext(ctx context.Context, p Provider, input any) fetchResult {
	done := make(chan fetchResult, 1)
	go func() {
		chunks, err := p.Fetch(ctx, input)
		done <- fetchResult{chunks: chunks, err: err}
	}()

	select {
	case <-ctx.Done():
		return fetchResult{err: ctx.Err()}
	case res := <-done:
		if ctx.Err() != nil {
			return fetchResult{err: ctx.Err()}
		}
		for _, chunk := range res.chunks {
			if strings.TrimSpace(chunk.ID) == "" {
				return fetchResult{err: errors.New("empty chunk id")}
			}
		}
		return res
	}
}

func collectProviders(ctx context.Context, ps []Provider, input any, stage int, meta *Metadata) ([]ProviderOutput, error) {
	for _, p := range ps {
		if strings.TrimSpace(p.Config().Name) == "" {
			return nil, invalid("invalid_provider", "empty provider name")
		}
	}

	outputs := make([]ProviderOutput, len(ps))
	stats := make([]ProviderStat, len(ps))
	group, groupCtx := errgroup.WithContext(ctx)

	for i, p := range ps {
		cfg := p.Config()
		group.Go(func() error {
			start := time.Now()
			timeout := cfg.Timeout
			if timeout == 0 {
				timeout = 5 * time.Second
			}
			childCtx, cancel := context.WithTimeout(groupCtx, timeout)
			defer cancel()

			res := fetchWithContext(childCtx, p, input)
			stat := ProviderStat{
				Name:       cfg.Name,
				Stage:      stage,
				Status:     "ok",
				ChunkCount: len(res.chunks),
				LatencyMs:  time.Since(start).Milliseconds(),
			}
			chunks := res.chunks

			if res.err != nil {
				stat.Status = "error"
				if errors.Is(res.err, context.DeadlineExceeded) {
					stat.Status = "timeout"
				}
				stat.Error = res.err.Error()
				stat.ChunkCount = 0
				chunks = nil

				if cfg.Required {
					return &Error{
						Code: "required_provider_failed",
						Err:  fmt.Errorf("%s: %w", cfg.Name, res.err),
					}
				}
			}

			stats[i] = stat
			outputs[i] = ProviderOutput{
				Name:     cfg.Name,
				Priority: cfg.Priority,
				Chunks:   chunks,
			}
			return nil
		})
	}

	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	meta.ProviderStats = append(meta.ProviderStats, stats...)
	for _, stat := range stats {
		if stat.Status != "ok" {
			meta.Warnings = append(meta.Warnings, ProviderWarning{
				Provider: stat.Name,
				Stage:    stage,
				Code:     stat.Status,
				Message:  stat.Error,
			})
		}
	}

	return outputs, nil
}
