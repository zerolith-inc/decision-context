package decisioncontext

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Provider interface {
	Config() ProviderConfig
	Fetch(context.Context, any) ([]ContextChunk, error)
}
type ProviderFunc func(context.Context, any) ([]ContextChunk, error)
type provider struct {
	config ProviderConfig
	fetch  ProviderFunc
}

func (p provider) Config() ProviderConfig { return p.config }
func (p provider) Fetch(ctx context.Context, input any) ([]ContextChunk, error) {
	return p.fetch(ctx, input)
}
func NewProvider(c ProviderConfig, f ProviderFunc) Provider {
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	return provider{c, f}
}

type fetched struct {
	chunks []ContextChunk
	err    error
}

// Bound even a provider that does not observe its context.
func fetch(ctx context.Context, p Provider, input any) fetched {
	done := make(chan fetched, 1)
	go func() { chunks, err := p.Fetch(ctx, input); done <- fetched{chunks, err} }()
	select {
	case <-ctx.Done():
		return fetched{err: ctx.Err()}
	case f := <-done:
		if ctx.Err() != nil {
			return fetched{err: ctx.Err()}
		}
		for _, c := range f.chunks {
			if strings.TrimSpace(c.ID) == "" {
				return fetched{err: errors.New("empty chunk id")}
			}
		}
		return f
	}
}
func collect(ctx context.Context, ps []Provider, input any, stage int, m *Metadata) ([]ProviderOutput, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make([]ProviderOutput, len(ps))
	stats := make([]ProviderStat, len(ps))
	type result struct {
		i      int
		stat   ProviderStat
		output ProviderOutput
		err    error
	}
	done := make(chan result, len(ps))
	for i, p := range ps {
		c := p.Config()
		if strings.TrimSpace(c.Name) == "" {
			return nil, invalid("invalid_provider", "empty provider name")
		}
		go func() {
			start := time.Now()
			timeout := c.Timeout
			if timeout == 0 {
				timeout = 5 * time.Second
			}
			child, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			f := fetch(child, p, input)
			stat := ProviderStat{c.Name, stage, "ok", len(f.chunks), time.Since(start).Milliseconds(), ""}
			var err error
			if f.err != nil {
				stat.Status = "error"
				if errors.Is(f.err, context.DeadlineExceeded) {
					stat.Status = "timeout"
				}
				stat.Error = f.err.Error()
				stat.ChunkCount = 0
				f.chunks = nil
				if c.Required {
					err = &Error{"required_provider_failed", fmt.Errorf("%s: %w", c.Name, f.err)}
				}
			}
			done <- result{i, stat, ProviderOutput{c.Name, c.Priority, f.chunks}, err}
		}()
	}
	for range ps {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-done:
			if r.err != nil {
				return nil, r.err
			}
			stats[r.i] = r.stat
			out[r.i] = r.output
		}
	}
	m.ProviderStats = append(m.ProviderStats, stats...)
	for _, s := range stats {
		if s.Status != "ok" {
			m.Warnings = append(m.Warnings, ProviderWarning{s.Name, stage, s.Status, s.Error})
		}
	}
	return out, nil
}
