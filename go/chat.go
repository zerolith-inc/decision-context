package decisioncontext

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type object = map[string]any

func schema(props object) object {
	return object{"type": "object", "properties": props, "required": slices.Sorted(maps.Keys(props)), "additionalProperties": false}
}
func chatRequest(in AdapterInput, format string) object {
	answers := object{}
	number := object{"type": "number"}
	for k, q := range in.Questions {
		if q.Type == "noul" {
			answers[k] = schema(object{"noul": number})
			continue
		}
		criteria, _ := q.criteria()
		probs := object{}
		fields := object{"confidence": number}
		switch c := criteria.(type) {
		case []string:
			for i := range c {
				probs[strconv.Itoa(i)] = number
			}
			fields["score"] = number
		case map[string]*string:
			for key := range c {
				probs[key] = number
			}
			fields["choice"] = object{"type": "string", "enum": slices.Sorted(maps.Keys(c))}
		}
		fields["probabilities"] = schema(probs)
		answers[k] = schema(fields)
	}
	response := object{"type": "json_schema", "json_schema": object{"name": "decisions", "strict": true, "schema": schema(object{"answers": schema(answers)})}}
	if format == "json_object" {
		response = object{"type": "json_object"}
	}
	b, _ := json.Marshal(in)
	return object{"model": in.Model, "temperature": 0, "response_format": response, "messages": []object{
		{"role": "system", "content": `Use the supplied state as evidence. Return JSON {"answers":{questionName:answer}}. For noul return {"noul": probability of true}. For choice or score return probabilities keyed by option or zero-based level index, confidence (maximum probability), and choice (winning option) or score (expected index, lowest first).`},
		{"role": "user", "content": string(b)},
	}}
}
func chatResponse(b []byte, out *AdapterOutput) ([]byte, string, error) {
	var chat struct {
		Model   string
		Choices []struct {
			Message struct{ Content, Refusal string }
			Finish  string `json:"finish_reason"`
		}
		Usage *struct {
			Input  int `json:"prompt_tokens"`
			Output int `json:"completion_tokens"`
		}
	}
	if err := json.Unmarshal(b, &chat); err != nil {
		return nil, "", err
	}
	if len(chat.Choices) == 0 {
		return nil, "", errors.New("missing chat choice")
	}
	if chat.Model != "" {
		out.Model = chat.Model
	}
	if chat.Usage != nil {
		out.Usage = &Usage{chat.Usage.Input, chat.Usage.Output}
	}
	c := chat.Choices[0]
	if c.Message.Refusal != "" {
		return nil, c.Message.Refusal, nil
	}
	if c.Finish == "content_filter" {
		return nil, c.Finish, nil
	}
	s := strings.TrimSpace(c.Message.Content)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimSpace(strings.TrimSuffix(s[3:], "```"))
		if len(s) >= 4 && strings.EqualFold(s[:4], "json") {
			s = s[4:]
		}
	}
	return []byte(s), "", nil
}
