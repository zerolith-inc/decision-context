package decisioncontext

import (
	"cmp"
	"context"
	"time"
)

// ProviderConfig describes a context provider's identity and execution policy.
type ProviderConfig struct {
	Name     string        `json:"name"`
	Priority int32         `json:"priority"`
	Timeout  time.Duration `json:"-"`
	Required bool          `json:"required"`
}

// Provider supplies ContextChunks for a decision request.
type Provider interface {
	Config() ProviderConfig
	Fetch(context.Context, any) ([]ContextChunk, error)
}

// ProviderFunc adapts a plain function to fetch ContextChunks.
type ProviderFunc func(context.Context, any) ([]ContextChunk, error)

type funcProvider struct {
	config ProviderConfig
	fetch  ProviderFunc
}

func (p funcProvider) Config() ProviderConfig {
	return p.config
}

func (p funcProvider) Fetch(ctx context.Context, input any) ([]ContextChunk, error) {
	return p.fetch(ctx, input)
}

// NewProvider wraps a ProviderFunc with ProviderConfig defaults (5s timeout).
func NewProvider(cfg ProviderConfig, fn ProviderFunc) Provider {
	cfg.Timeout = cmp.Or(cfg.Timeout, 5*time.Second)
	return funcProvider{config: cfg, fetch: fn}
}

func defaultProviderConfig(cfg ProviderConfig, name string, timeout time.Duration) ProviderConfig {
	cfg.Name = cmp.Or(cfg.Name, name)
	cfg.Timeout = cmp.Or(cfg.Timeout, timeout)
	return cfg
}
