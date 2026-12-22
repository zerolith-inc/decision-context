package decisioncontext

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
)

const (
	defaultCloudflareBaseURL = "https://api.cloudflare.com/client/v4"
	defaultCloudflareModel   = "@cf/typesafe/jev"
)

// CloudflareConfig configures the Cloudflare Workers AI adapter.
type CloudflareConfig struct {
	AdapterConfig
	AccountID string
}

type cloudflareErrorEntry struct {
	message string
}

func (e *cloudflareErrorEntry) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		e.message = text
		return nil
	}
	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	e.message = obj.Message
	return nil
}

// CloudflareAdapter creates an adapter targeting Cloudflare Workers AI.
func CloudflareAdapter(cfg CloudflareConfig) Adapter {
	cfg.AccountID = cmp.Or(cfg.AccountID, os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	base, root, hasCustomBase := normalizeAdapterConfig(cfg.AdapterConfig, defaultCloudflareBaseURL, "CLOUDFLARE_API_TOKEN")

	return checkedAdapterFunc(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		if base.APIKey == "" && !hasCustomBase {
			return AdapterOutput{}, &Error{Code: "missing_api_key", Err: errors.New("missing CLOUDFLARE_API_TOKEN")}
		}
		accountID := strings.TrimSpace(cfg.AccountID)
		if accountID == "" {
			return AdapterOutput{}, &Error{Code: "missing_account_id", Err: errors.New("missing Cloudflare account ID")}
		}

		selected := cmp.Or(in.Model, base.Model, defaultCloudflareModel)
		questions := in.Questions
		in.Model = ""
		payload, err := json.Marshal(in)
		if err != nil {
			return AdapterOutput{}, err
		}

		// Escape AccountID while preserving '/' inside model identifiers.
		suffix := "/accounts/" + url.PathEscape(accountID) + "/ai/run/" + selected
		endpoint := strings.TrimSuffix(root, suffix) + suffix
		data, statusCode, err := base.postJSON(ctx, endpoint, payload)
		if err != nil {
			return AdapterOutput{}, err
		}

		var envelope struct {
			Success *bool                  `json:"success"`
			Errors  []cloudflareErrorEntry `json:"errors"`
			Result  json.RawMessage        `json:"result"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			return AdapterOutput{}, err
		}
		if envelope.Success != nil && !*envelope.Success {
			msgs := make([]string, 0, len(envelope.Errors))
			for _, entry := range envelope.Errors {
				msgs = append(msgs, entry.message)
			}
			return AdapterOutput{}, &AdapterError{
				StatusCode: statusCode,
				Body:       joinErrorMessages(msgs, "Cloudflare request failed"),
			}
		}

		body := data
		if len(envelope.Result) > 0 && string(envelope.Result) != "null" {
			body = envelope.Result
		}
		return parseSystemOneResponse(body, questions, selected)
	})
}
