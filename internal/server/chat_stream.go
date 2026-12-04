package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"openai-proxy/internal/proxy"
)

func chatEvent(writer http.ResponseWriter, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(writer, "data: %s\n\n", data); err != nil {
		return err
	}
	return http.NewResponseController(writer).Flush()
}

type chatStream struct {
	writer       http.ResponseWriter
	includeUsage bool
	meta         responsesResult
	tools        map[int]int
}

func (stream *chatStream) chunk(delta jsonObject, reason any) error {
	if stream.meta.ID == "" {
		return fmt.Errorf("missing response.created event")
	}
	payload := stream.meta.envelope("chat.completion.chunk", []jsonObject{{"index": 0, "delta": delta, "finish_reason": reason}})
	if stream.includeUsage {
		payload["usage"] = nil
	}
	return chatEvent(stream.writer, payload)
}

func (stream *chatStream) event(data []byte) (bool, error) {
	var event struct {
		Type        string
		Response    responsesResult
		Item        responsesItem
		OutputIndex int `json:"output_index"`
		Delta       string
		Message     string
		Error       struct {
			Code    string
			Type    string
			Message string
		}
	}
	if err := json.Unmarshal(data, &event); err != nil || event.Type == "" {
		return false, fmt.Errorf("invalid upstream Responses event")
	}
	switch event.Type {
	case "response.created":
		stream.meta = event.Response
		return false, stream.chunk(jsonObject{"role": "assistant", "content": ""}, nil)
	case "response.output_text.delta":
		return false, stream.chunk(jsonObject{"content": event.Delta}, nil)
	case "response.refusal.delta":
		return false, stream.chunk(jsonObject{"refusal": event.Delta}, nil)
	case "response.output_item.added":
		switch event.Item.Type {
		case "message", "reasoning":
			return false, nil
		case "function_call":
		default:
			return false, fmt.Errorf("unsupported upstream output item")
		}
		if event.Item.CallID == "" || event.Item.Name == "" {
			return false, fmt.Errorf("invalid upstream function call")
		}
		index := len(stream.tools)
		stream.tools[event.OutputIndex] = index
		return false, stream.chunk(jsonObject{"tool_calls": []jsonObject{{"index": index, "id": event.Item.CallID, "type": "function", "function": jsonObject{"name": event.Item.Name, "arguments": event.Item.Arguments}}}}, nil)
	case "response.function_call_arguments.delta":
		index, exists := stream.tools[event.OutputIndex]
		if !exists {
			return false, fmt.Errorf("unknown upstream function call")
		}
		return false, stream.chunk(jsonObject{"tool_calls": []jsonObject{{"index": index, "function": jsonObject{"arguments": event.Delta}}}}, nil)
	case "response.completed", "response.incomplete", "response.failed":
		if event.Response.Error != nil {
			message := strings.TrimSpace(strings.Join([]string{event.Response.Error.Code, event.Response.Error.Type, event.Response.Error.Message}, ": "))
			if message != "" && proxy.IsQuotaErrorMessage(message) {
				return false, fmt.Errorf("upstream generation failed: %s", message)
			}
		}
		reason, err := event.Response.finishReason(len(stream.tools) > 0)
		if err != nil {
			return false, err
		}
		if err = stream.chunk(jsonObject{}, reason); err != nil {
			return false, err
		}
		if usage := event.Response.chatUsage(); stream.includeUsage && usage != nil {
			payload := event.Response.envelope("chat.completion.chunk", []jsonObject{})
			payload["usage"] = usage
			if err = chatEvent(stream.writer, payload); err != nil {
				return false, err
			}
		}
		_, err = io.WriteString(stream.writer, "data: [DONE]\n\n")
		return true, err
	case "error":
		message := event.Message
		if message == "" {
			message = event.Error.Message
		}
		if message == "" {
			message = event.Error.Type
		}
		if message == "" {
			message = event.Error.Code
		}
		return false, fmt.Errorf("upstream stream error: %s", message)
	}
	return false, nil
}

func convertChatStream(writer http.ResponseWriter, reader io.Reader, includeUsage bool) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), chatResponseLimit)
	stream := chatStream{writer: writer, includeUsage: includeUsage, tools: make(map[int]int)}
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if data.Len() == 0 {
				continue
			}
			done, err := stream.event(data.Bytes())
			if err != nil || done {
				return err
			}
			data.Reset()
			continue
		}
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if data.Len()+len(value)+1 > chatResponseLimit {
				return fmt.Errorf("upstream SSE event exceeds size limit")
			}
			data.Write(bytes.TrimPrefix(value, []byte(" ")))
			data.WriteByte('\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
