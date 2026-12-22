package decisioncontext

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	defaultSystemOnePath   = "/v1/systemone"
	defaultTypeSafeBaseURL = "https://api.typesafe.ai"
	defaultVercelBaseURL   = "https://ai-gateway.vercel.sh/typesafe"
	defaultOpenRouterURL   = "https://openrouter.ai/api"
	defaultOrcaRouterURL   = "https://api.orcarouter.ai"
)

// AdapterConfig configures System One HTTP adapters.
type AdapterConfig struct {
	RetryConfig
	BaseURL string
	APIKey  string
	Model   string
	Client  *http.Client
	Timeout time.Duration
}

// SystemOneAdapter creates an adapter for any System One compatible endpoint.
func SystemOneAdapter(cfg AdapterConfig) Adapter {
	return newSystemOneAdapter(cfg, "", "", "")
}

// TypeSafeAdapter creates an adapter targeting TypeSafe's System One API.
func TypeSafeAdapter(cfg AdapterConfig) Adapter {
	cfg.BaseURL = cmp.Or(cfg.BaseURL, os.Getenv("TYPESAFE_BASE_URL"))
	cfg.Model = cmp.Or(cfg.Model, os.Getenv("TYPESAFE_DEFAULT_MODEL"))
	return newSystemOneAdapter(cfg, defaultTypeSafeBaseURL, "jev-latest", "TYPESAFE_API_KEY")
}

// VercelAdapter creates an adapter targeting Vercel AI Gateway's System One API.
func VercelAdapter(cfg AdapterConfig) Adapter {
	cfg.APIKey = cmp.Or(cfg.APIKey, os.Getenv("AI_GATEWAY_API_KEY"))
	return newSystemOneAdapter(cfg, defaultVercelBaseURL, "jev-latest", "VERCEL_AI_GATEWAY_API_KEY")
}

// OpenRouterAdapter creates an adapter targeting OpenRouter's System One API.
func OpenRouterAdapter(cfg AdapterConfig) Adapter {
	return newSystemOneAdapter(cfg, defaultOpenRouterURL, "typesafe/jev-latest", "OPENROUTER_API_KEY")
}

// OrcaRouterAdapter creates an adapter targeting OrcaRouter's System One API.
func OrcaRouterAdapter(cfg AdapterConfig) Adapter {
	return newSystemOneAdapter(cfg, defaultOrcaRouterURL, "typesafe/jev-latest", "ORCAROUTER_API_KEY")
}

func normalizeAdapterConfig(cfg AdapterConfig, defaultBase, envKey string) (AdapterConfig, string, bool) {
	hasCustomBase := isCustomBaseURL(cfg.BaseURL, defaultBase)
	if envKey != "" {
		cfg.APIKey = cmp.Or(cfg.APIKey, os.Getenv(envKey))
	}
	cfg.Timeout = cmp.Or(cfg.Timeout, 10*time.Second)
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	root := strings.TrimRight(cmp.Or(cfg.BaseURL, defaultBase), "/")
	return cfg, root, hasCustomBase
}

func normalizeSystemOneBase(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	return strings.TrimRight(strings.TrimSuffix(trimmed, defaultSystemOnePath), "/")
}

func isCustomBaseURL(configured, defaultBase string) bool {
	trimmed := normalizeSystemOneBase(configured)
	if trimmed == "" {
		return false
	}
	return trimmed != normalizeSystemOneBase(defaultBase)
}

func newSystemOneAdapter(cfg AdapterConfig, defaultBase, defaultModel, envKey string) Adapter {
	cfg, root, hasCustomBase := normalizeAdapterConfig(cfg, defaultBase, envKey)

	return checkedAdapterFunc(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		if root == "" {
			return AdapterOutput{}, invalid("missing_base_url", "missing BaseURL")
		}
		if cfg.APIKey == "" && !hasCustomBase {
			keyName := cmp.Or(envKey, "API key")
			return AdapterOutput{}, &Error{Code: "missing_api_key", Err: fmt.Errorf("missing %s", keyName)}
		}

		selected := cmp.Or(in.Model, cfg.Model, defaultModel)
		if selected == "" {
			return AdapterOutput{}, &Error{Code: "missing_model", Err: errors.New("missing model")}
		}

		questions := in.Questions
		in.Model = selected
		payload, err := json.Marshal(in)
		if err != nil {
			return AdapterOutput{}, err
		}

		endpoint := strings.TrimSuffix(root, defaultSystemOnePath) + defaultSystemOnePath
		data, _, err := cfg.postJSON(ctx, endpoint, payload)
		if err != nil {
			return AdapterOutput{}, err
		}

		return parseSystemOneResponse(data, questions, selected)
	})
}
