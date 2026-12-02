package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type jsonObject = map[string]any

func objectFields(value any, path, allowed string) (jsonObject, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object", path)
	}
	fields := strings.Fields(allowed)
	for key := range object {
		if !slices.Contains(fields, key) {
			return nil, fmt.Errorf("unsupported parameter: %s.%s", path, key)
		}
	}
	return object, nil
}

func chatRequest(body []byte) ([]byte, bool, error) {
	var input jsonObject
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if !json.Valid(body) || decoder.Decode(&input) != nil || input == nil {
		return nil, false, fmt.Errorf("expected a JSON object")
	}
	if model, ok := input["model"].(string); !ok || strings.TrimSpace(model) == "" {
		return nil, false, fmt.Errorf("model is required")
	}
	messages, ok := input["messages"].([]any)
	if !ok || len(messages) == 0 {
		return nil, false, fmt.Errorf("messages must be a non-empty array")
	}
	items := []any{}
	for index, value := range messages {
		converted, err := chatMessage(value)
		if err != nil {
			return nil, false, fmt.Errorf("messages[%d]: %w", index, err)
		}
		items = append(items, converted...)
	}
	out := jsonObject{"input": items, "store": false}
	includeUsage := false
	for key, value := range input {
		if value == nil {
			continue
		}
		switch key {
		case "messages":
		case "model", "temperature", "top_p", "metadata", "service_tier", "parallel_tool_calls", "user", "safety_identifier", "prompt_cache_key", "prompt_cache_retention":
			out[key] = value
		case "store", "stream":
			if _, ok := value.(bool); !ok {
				return nil, false, fmt.Errorf("%s must be boolean", key)
			}
			out[key] = value
		case "max_tokens", "max_completion_tokens":
			if input["max_tokens"] != nil && input["max_completion_tokens"] != nil {
				return nil, false, fmt.Errorf("provide only one of max_tokens and max_completion_tokens")
			}
			limit, ok := value.(json.Number)
			number, err := limit.Int64()
			if !ok || err != nil || number < 16 {
				return nil, false, fmt.Errorf("%s must be an integer of at least 16 for the Responses upstream", key)
			}
			out["max_output_tokens"] = value
		case "n":
			if value != json.Number("1") {
				return nil, false, fmt.Errorf("only n=1 is supported")
			}
		case "reasoning_effort":
			out["reasoning"] = jsonObject{"effort": value}
		case "verbosity":
			textOptions(out)["verbosity"] = value
		case "stream_options":
			options, err := objectFields(value, key, "include_usage")
			if err != nil {
				return nil, false, err
			}
			if input["stream"] != true {
				return nil, false, fmt.Errorf("stream_options requires stream=true")
			}
			if flag, exists := options["include_usage"]; exists {
				includeUsage, ok = flag.(bool)
				if !ok {
					return nil, false, fmt.Errorf("include_usage must be boolean")
				}
			}
		case "response_format":
			format, err := objectFields(value, key, "type json_schema")
			if err != nil {
				return nil, false, err
			}
			switch format["type"] {
			case "json_schema":
				schema, err := objectFields(format["json_schema"], "json_schema", "name description schema strict")
				if err != nil {
					return nil, false, err
				}
				schema["type"] = "json_schema"
				textOptions(out)["format"] = schema
			case "text", "json_object":
				if len(format) != 1 {
					return nil, false, fmt.Errorf("unexpected json_schema for response_format.type")
				}
				textOptions(out)["format"] = format
			default:
				return nil, false, fmt.Errorf("unsupported response_format.type")
			}
		case "tools":
			tools, ok := value.([]any)
			if !ok {
				return nil, false, fmt.Errorf("tools must be an array")
			}
			result := []any{}
			for _, tool := range tools {
				function, err := functionTool(tool, false)
				if err != nil {
					return nil, false, err
				}
				result = append(result, function)
			}
			out[key] = result
		case "tool_choice":
			if choice, ok := value.(string); ok {
				out[key] = choice
			} else {
				function, err := functionTool(value, true)
				if err != nil {
					return nil, false, err
				}
				out[key] = function
			}
		case "modalities":
			list, ok := value.([]any)
			if !ok || len(list) != 1 || list[0] != "text" {
				return nil, false, fmt.Errorf("only text output is supported")
			}
		case "logprobs":
			if value != false {
				return nil, false, fmt.Errorf("logprobs is not supported")
			}
		case "frequency_penalty", "presence_penalty":
			penalty, ok := value.(json.Number)
			if number, err := penalty.Float64(); !ok || err != nil || number != 0 {
				return nil, false, fmt.Errorf("only zero %s is supported", key)
			}
		default:
			return nil, false, fmt.Errorf("unsupported Chat parameter for Responses: %s", key)
		}
	}
	data, err := json.Marshal(out)
	return data, includeUsage, err
}

func textOptions(out jsonObject) jsonObject {
	if text, ok := out["text"].(jsonObject); ok {
		return text
	}
	text := jsonObject{}
	out["text"] = text
	return text
}

func functionTool(value any, choice bool) (jsonObject, error) {
	tool, err := objectFields(value, "tool", "type function")
	if err != nil {
		return nil, err
	}
	if tool["type"] != "function" {
		return nil, fmt.Errorf("only function tools are supported")
	}
	fields := "name"
	if !choice {
		fields += " description parameters strict"
	}
	function, err := objectFields(tool["function"], "tool.function", fields)
	if err != nil {
		return nil, err
	}
	if name, _ := function["name"].(string); name == "" {
		return nil, fmt.Errorf("function name is required")
	}
	function["type"] = "function"
	if !choice && function["strict"] == nil {
		function["strict"] = false
	}
	return function, nil
}

func chatMessage(value any) ([]any, error) {
	message, err := objectFields(value, "message", "role content tool_calls tool_call_id")
	if err != nil {
		return nil, err
	}
	role, _ := message["role"].(string)
	content := message["content"]
	if role != "assistant" && message["tool_calls"] != nil || role != "tool" && message["tool_call_id"] != nil {
		return nil, fmt.Errorf("tool fields do not match role")
	}
	if role == "tool" {
		id, _ := message["tool_call_id"].(string)
		if id == "" {
			return nil, fmt.Errorf("tool_call_id is required")
		}
		output, err := chatContent(content, false)
		if err != nil {
			return nil, err
		}
		return []any{jsonObject{"type": "function_call_output", "call_id": id, "output": output}}, nil
	}
	if role != "system" && role != "developer" && role != "user" && role != "assistant" {
		return nil, fmt.Errorf("unsupported message role")
	}
	var items []any
	if content != nil {
		parts, err := chatContent(content, role == "user")
		if err != nil {
			return nil, err
		}
		items = append(items, jsonObject{"role": role, "content": parts})
	}
	if value := message["tool_calls"]; value != nil {
		calls, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("tool_calls must be an array")
		}
		for _, value := range calls {
			call, err := objectFields(value, "tool_call", "id type function")
			if err != nil {
				return nil, err
			}
			function, err := objectFields(call["function"], "tool_call.function", "name arguments")
			if err != nil {
				return nil, err
			}
			id, _ := call["id"].(string)
			name, _ := function["name"].(string)
			args, ok := function["arguments"].(string)
			if call["type"] != "function" || id == "" || name == "" || !ok {
				return nil, fmt.Errorf("invalid function tool_call")
			}
			items = append(items, jsonObject{"type": "function_call", "call_id": id, "name": name, "arguments": args})
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("content or tool_calls required")
	}
	return items, nil
}

func chatContent(value any, allowImage bool) (any, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	parts, ok := value.([]any)
	if !ok || len(parts) == 0 {
		return nil, fmt.Errorf("expected text or content parts")
	}
	out := []any{}
	for _, part := range parts {
		item, ok := part.(jsonObject)
		if !ok {
			return nil, fmt.Errorf("invalid content part")
		}
		switch item["type"] {
		case "text":
			text, ok := item["text"].(string)
			if !ok || len(item) != 2 {
				return nil, fmt.Errorf("invalid text part")
			}
			out = append(out, jsonObject{"type": "input_text", "text": text})
		case "image_url":
			image, err := objectFields(item["image_url"], "image_url", "url detail")
			if err != nil {
				return nil, err
			}
			url, _ := image["url"].(string)
			if !allowImage || len(item) != 2 || url == "" {
				return nil, fmt.Errorf("invalid image_url part")
			}
			converted := jsonObject{"type": "input_image", "image_url": url}
			if detail := image["detail"]; detail != nil {
				converted["detail"] = detail
			}
			out = append(out, converted)
		default:
			return nil, fmt.Errorf("unsupported content part type")
		}
	}
	return out, nil
}
