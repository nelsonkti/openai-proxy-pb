package server

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const chatResponseLimit = 32 << 20

type responsesItem struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	CallID    string `json:"call_id"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type    string
		Text    string
		Refusal string
	} `json:"content"`
}

type responsesResult struct {
	ID         string                  `json:"id"`
	Created    int64                   `json:"created_at"`
	Model      string                  `json:"model"`
	Tier       string                  `json:"service_tier"`
	Status     string                  `json:"status"`
	Incomplete struct{ Reason string } `json:"incomplete_details"`
	Error      *struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
	Output []responsesItem            `json:"output"`
	Usage  map[string]json.RawMessage `json:"usage"`
}

func (result responsesResult) chatUsage() any {
	if result.Usage == nil {
		return nil
	}
	usage := jsonObject{}
	for source, target := range map[string]string{"input_tokens": "prompt_tokens", "output_tokens": "completion_tokens", "total_tokens": "total_tokens", "input_tokens_details": "prompt_tokens_details", "output_tokens_details": "completion_tokens_details"} {
		if value := result.Usage[source]; value != nil {
			usage[target] = value
		}
	}
	return usage
}

func (result responsesResult) envelope(kind string, choices []jsonObject) jsonObject {
	payload := jsonObject{"id": result.ID, "model": result.Model, "created": result.Created, "object": kind, "choices": choices}
	if result.Tier != "" {
		payload["service_tier"] = result.Tier
	}
	return payload
}

func (result responsesResult) finishReason(tools bool) (string, error) {
	if result.ID == "" {
		return "", fmt.Errorf("missing upstream response id")
	}
	switch result.Status {
	case "completed":
		if tools {
			return "tool_calls", nil
		}
		return "stop", nil
	case "incomplete":
		switch result.Incomplete.Reason {
		case "max_output_tokens":
			return "length", nil
		case "content_filter":
			return "content_filter", nil
		}
	}
	if result.Error != nil && (result.Error.Code != "" || result.Error.Type != "" || result.Error.Message != "") {
		return "", fmt.Errorf("upstream generation failed: %s", strings.TrimSpace(strings.Join([]string{result.Error.Code, result.Error.Type, result.Error.Message}, ": ")))
	}
	return "", fmt.Errorf("unexpected upstream response status: %s", result.Status)
}

func convertChatResult(reader io.Reader) (jsonObject, error) {
	data, err := io.ReadAll(io.LimitReader(reader, chatResponseLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > chatResponseLimit {
		return nil, fmt.Errorf("upstream JSON response exceeds size limit")
	}
	var result responsesResult
	if json.Unmarshal(data, &result) != nil {
		return nil, fmt.Errorf("invalid upstream Responses JSON")
	}
	var text, refusal strings.Builder
	var calls []jsonObject
	for _, item := range result.Output {
		switch item.Type {
		case "reasoning":
			continue
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					text.WriteString(part.Text)
				case "refusal":
					refusal.WriteString(part.Refusal)
				default:
					return nil, fmt.Errorf("unsupported upstream content type: %s", part.Type)
				}
			}
		case "function_call":
			if item.CallID == "" || item.Name == "" {
				return nil, fmt.Errorf("invalid upstream function call")
			}
			calls = append(calls, jsonObject{"type": "function", "id": item.CallID, "function": jsonObject{"name": item.Name, "arguments": item.Arguments}})
		default:
			return nil, fmt.Errorf("unsupported upstream output type: %s", item.Type)
		}
	}
	reason, err := result.finishReason(len(calls) > 0)
	if err != nil {
		return nil, err
	}
	message := jsonObject{"role": "assistant", "content": nil}
	if text.Len() > 0 || len(calls) == 0 && refusal.Len() == 0 {
		message["content"] = text.String()
	}
	if refusal.Len() > 0 {
		message["refusal"] = refusal.String()
	}
	if len(calls) > 0 {
		message["tool_calls"] = calls
	}
	payload := result.envelope("chat.completion", []jsonObject{{"index": 0, "message": message, "finish_reason": reason}})
	if usage := result.chatUsage(); usage != nil {
		payload["usage"] = usage
	}
	return payload, nil
}
