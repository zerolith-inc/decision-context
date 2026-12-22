package decisioncontext

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type AdapterConfig struct {
	BaseURL, APIKey, Model, AccountID string
	Client                            *http.Client
	Timeout                           time.Duration
	MaxRetries                        *int
	ResponseFormat                    string
}

func TypeSafeAdapter(c AdapterConfig) Adapter {
	c.BaseURL = cmp.Or(c.BaseURL, os.Getenv("TYPESAFE_BASE_URL"))
	c.Model = cmp.Or(c.Model, os.Getenv("TYPESAFE_DEFAULT_MODEL"))
	return builtin(c, "https://api.typesafe.ai", "jev-latest", "TYPESAFE_API_KEY")
}
func CloudflareAdapter(c AdapterConfig) Adapter {
	c.AccountID = cmp.Or(c.AccountID, os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	return builtin(c, "https://api.cloudflare.com/client/v4", "@cf/typesafe/jev", "CLOUDFLARE_API_TOKEN")
}
func VercelAdapter(c AdapterConfig) Adapter {
	c.APIKey = cmp.Or(c.APIKey, os.Getenv("AI_GATEWAY_API_KEY"))
	return builtin(c, "https://ai-gateway.vercel.sh/typesafe", "jev-latest", "VERCEL_AI_GATEWAY_API_KEY")
}
func OpenRouterAdapter(c AdapterConfig) Adapter {
	return builtin(c, "https://openrouter.ai/api", "typesafe/jev-latest", "OPENROUTER_API_KEY")
}
func OrcaRouterAdapter(c AdapterConfig) Adapter {
	return builtin(c, "https://api.orcarouter.ai", "typesafe/jev-latest", "ORCAROUTER_API_KEY")
}
func OpenAICompatAdapter(c AdapterConfig) Adapter {
	c.BaseURL = cmp.Or(c.BaseURL, os.Getenv("OPENAI_BASE_URL"))
	c.Timeout = cmp.Or(c.Timeout, 30*time.Second)
	return builtin(c, "https://api.openai.com/v1", "gpt-4o-mini", "OPENAI_API_KEY")
}
func builtin(c AdapterConfig, base, model, key string) Adapter {
	compat, cloud := key == "OPENAI_API_KEY", key == "CLOUDFLARE_API_TOKEN"
	local := compat && c.BaseURL != ""
	c.APIKey = cmp.Or(c.APIKey, os.Getenv(key))
	c.Timeout = cmp.Or(c.Timeout, 10*time.Second)
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	root := strings.TrimRight(cmp.Or(c.BaseURL, base), "/")
	return checkedAdapterFunc(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		var out AdapterOutput
		if c.APIKey == "" && !local {
			return out, fmt.Errorf("missing %s", key)
		}
		selected := cmp.Or(in.Model, c.Model, model)
		qs := in.Questions
		in.Model = selected
		suffix := "/v1/systemone"
		var body any = in
		switch {
		case cloud:
			if c.AccountID == "" {
				return out, errors.New("missing Cloudflare account ID")
			}
			suffix = "/accounts/" + c.AccountID + "/ai/run/" + selected
			in.Model = ""
			body = in
		case compat:
			suffix = "/chat/completions"
			body = chatRequest(in, c.ResponseFormat)
		}
		b, err := json.Marshal(body)
		if err != nil {
			return out, err
		}
		data, err := c.post(ctx, strings.TrimSuffix(root, suffix)+suffix, b)
		if err != nil {
			return out, err
		}
		out.Model = selected
		out.Calibrated = !compat
		if compat {
			var refusal string
			data, refusal, err = chatResponse(data, &out)
			if err != nil {
				return out, err
			}
			if refusal != "" {
				out.Answers = map[string]RawAnswer{}
				for k := range qs {
					out.Answers[k] = RawAnswer{Type: "refusal", Reason: refusal}
				}
				return out, nil
			}
		}
		if cloud {
			var envelope struct {
				Success *bool
				Result  json.RawMessage
			}
			if err = json.Unmarshal(data, &envelope); err != nil {
				return out, err
			}
			if envelope.Success != nil && !*envelope.Success {
				return out, errors.New("Cloudflare request failed")
			}
			if envelope.Result != nil {
				data = envelope.Result
			}
		}
		var response struct {
			Model   string
			Answers map[string]json.RawMessage
			Usage   *Usage
		}
		if err = json.Unmarshal(data, &response); err != nil {
			return out, err
		}
		if response.Answers == nil && compat {
			if err = json.Unmarshal(data, &response.Answers); err != nil {
				return out, err
			}
		}
		out.Model = cmp.Or(response.Model, out.Model)
		if response.Usage != nil {
			out.Usage = response.Usage
		}
		out.Answers = map[string]RawAnswer{}
		for k, q := range qs {
			a, err := parseAnswer(response.Answers[k], q)
			if err != nil {
				return out, fmt.Errorf("adapter protocol for %q: %w", k, err)
			}
			out.Answers[k] = a
		}
		return out, nil
	})
}
func clamp(v float64) float64 { return min(1, max(0, v)) }
func parseAnswer(b json.RawMessage, q Question) (RawAnswer, error) {
	var w struct {
		Type, Choice, Reason    string
		Refusal                 any
		Noul, Confidence, Score *float64
		Probabilities, Scores   map[string]*float64
	}
	var a RawAnswer
	if err := json.Unmarshal(b, &w); err != nil {
		return a, err
	}
	reason, _ := w.Refusal.(string)
	if w.Type == "refusal" || w.Refusal == true || reason != "" {
		return RawAnswer{Type: "refusal", Reason: cmp.Or(w.Reason, reason)}, nil
	}
	if w.Type != "" && w.Type != q.Type {
		return a, errors.New("wrong answer type")
	}
	a.Type = q.Type
	if q.Type == "noul" {
		if w.Noul == nil {
			return a, errors.New("missing noul")
		}
		a.Noul = clamp(*w.Noul)
		return a, nil
	}
	values := w.Probabilities
	if values == nil {
		values = w.Scores
	}
	if len(values) == 0 {
		return a, errors.New("missing probabilities")
	}
	probs := make(map[string]float64, len(values))
	for key, v := range values {
		if v == nil || !probability(*v) {
			return a, errors.New("invalid probability")
		}
		probs[key] = *v
		a.Confidence = max(a.Confidence, *v)
	}
	criteria, _ := q.criteria()
	switch options := criteria.(type) {
	case []string:
		// Numeric labels can overlap indexes. Choose one interpretation for the entire response.
		if !allScoreIndexes(probs, len(options)) {
			indexed := make(map[string]float64, len(probs))
			for label, v := range probs {
				i := slices.Index(options, label)
				if i < 0 {
					return a, errors.New("invalid score label")
				}
				indexed[strconv.Itoa(i)] = v
			}
			probs = indexed
		}
	case map[string]*string:
		if !validChoice(options, w.Choice, probs) {
			return a, errors.New("invalid choice or probability key")
		}
	}
	a.Probabilities = probs
	if w.Confidence != nil {
		a.Confidence = *w.Confidence
	}

	if q.Type == "score" {
		if w.Score == nil {
			return a, errors.New("missing score")
		}
		a.Score = *w.Score
	} else {
		a.Choice = w.Choice
	}
	return a, nil
}

func allScoreIndexes(probs map[string]float64, count int) bool {
	for key := range probs {
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= count || strconv.Itoa(i) != key {
			return false
		}
	}
	return true
}
