package funnel

import (
	"encoding/json"
	"fmt"
	"strings"
)

const defaultBudgetOutputTokens int64 = 8192

type keyBudgetRequestError struct {
	Code    string
	Param   string
	Message string
}

func (e *keyBudgetRequestError) Error() string   { return e.Message }
func (e *keyBudgetRequestError) StatusCode() int { return 400 }

func budgetRequestFailure(code, param, message string, args ...any) error {
	return &keyBudgetRequestError{Code: code, Param: param, Message: fmt.Sprintf(message, args...)}
}

type boundedRequest struct {
	body             []byte
	inputTokenBound  int64
	outputTokenBound int64
	serviceTier      string
}

func boundBudgetRequest(body []byte, path string) (boundedRequest, error) {
	switch path {
	case "/v1/responses", "/backend-api/codex/responses", "/v1/chat/completions", "/v1/messages":
	default:
		return boundedRequest{}, budgetRequestFailure("unsupported_endpoint", "", "This endpoint is not supported with strict API key budgets. Use Responses, Chat Completions, or Messages generation.")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return boundedRequest{}, budgetRequestFailure("invalid_json", "", "Request body must be a JSON object.")
	}
	if !plainPolicyFields(body, "max_output_tokens", "max_completion_tokens", "max_tokens", "service_tier", "n", "previous_response_id", "conversation", "tools", "input", "messages") {
		return boundedRequest{}, budgetRequestFailure("invalid_request", "", "Budget request fields must occur once each, in lower case.")
	}
	for _, field := range []string{"previous_response_id", "conversation"} {
		if raw, ok := fields[field]; ok && string(raw) != "null" {
			return boundedRequest{}, budgetRequestFailure("unsupported_parameter", field, "Parameter '%s' is not supported with strict API key budgets. Send the full conversation as self-contained input instead.", field)
		}
	}
	if raw, ok := fields["n"]; ok {
		var n int64
		if json.Unmarshal(raw, &n) != nil || n != 1 {
			return boundedRequest{}, budgetRequestFailure("invalid_value", "n", "Strict API key budgets require n=1.")
		}
	}
	var tools []struct {
		Type string `json:"type"`
	}
	if raw, ok := fields["tools"]; ok {
		if json.Unmarshal(raw, &tools) != nil {
			return boundedRequest{}, budgetRequestFailure("invalid_type", "tools", "Parameter 'tools' must be an array of tool objects.")
		}
		for index, tool := range tools {
			if tool.Type != "" && tool.Type != "function" && tool.Type != "custom" {
				return boundedRequest{}, budgetRequestFailure("unsupported_parameter", fmt.Sprintf("tools[%d].type", index), "Tool type '%s' is not supported with strict API key budgets because its server-side usage cannot be bounded. Remove this tool or use client-executed function/custom tools. The key's budget is not exhausted.", tool.Type)
			}
		}
	}
	// Images, audio, files and remote references cannot be bounded by JSON size.
	for _, field := range []string{"input", "messages"} {
		var value any
		if raw, ok := fields[field]; ok {
			if json.Unmarshal(raw, &value) != nil || !budgetTextInput(value) {
				return boundedRequest{}, budgetRequestFailure("unsupported_parameter", field, "Parameter '%s' must contain self-contained text with strict API key budgets. Remote references, images, audio, and files are not supported.", field)
			}
		}
	}

	outputFields := []string{"max_output_tokens"}
	if path == "/v1/messages" {
		outputFields = []string{"max_tokens"}
	} else if path == "/v1/chat/completions" {
		outputFields = []string{"max_completion_tokens", "max_tokens"}
	}
	outputLimit := defaultBudgetOutputTokens
	providedLimit := false
	for _, outputField := range outputFields {
		raw, ok := fields[outputField]
		if !ok {
			continue
		}
		providedLimit = true
		var requested int64
		if err := json.Unmarshal(raw, &requested); err != nil || requested < 1 {
			return boundedRequest{}, budgetRequestFailure("invalid_value", outputField, "Parameter '%s' must be a positive integer.", outputField)
		}
		if requested < outputLimit {
			outputLimit = requested
		}
	}
	if !providedLimit {
		outputFields = outputFields[:1]
	}
	encodedLimit, _ := json.Marshal(outputLimit)
	for _, outputField := range outputFields {
		if _, ok := fields[outputField]; ok || !providedLimit {
			fields[outputField] = encodedLimit
		}
	}
	updated, err := json.Marshal(fields)
	if err != nil {
		return boundedRequest{}, fmt.Errorf("could not apply output token limit")
	}

	var metadata struct {
		ServiceTier string `json:"service_tier"`
	}
	_ = json.Unmarshal(updated, &metadata)
	return boundedRequest{
		body:             updated,
		inputTokenBound:  int64(len(body)),
		outputTokenBound: outputLimit,
		serviceTier:      metadata.ServiceTier,
	}, nil
}

func budgetTextInput(value any) bool {
	switch v := value.(type) {
	case []any:
		for _, child := range v {
			if !budgetTextInput(child) {
				return false
			}
		}
	case map[string]any:
		for name, child := range v {
			switch strings.ToLower(name) {
			case "image_url", "file_id", "file_url", "file_data", "input_audio", "audio", "source":
				return false
			case "type":
				if typ, ok := child.(string); ok {
					switch typ {
					case "image", "input_image", "image_url", "input_file", "file", "document", "input_audio", "audio", "video", "item_reference":
						return false
					}
				}
			}
			if !budgetTextInput(child) {
				return false
			}
		}
	}
	return true
}
