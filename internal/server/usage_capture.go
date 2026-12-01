package server

import (
	"bytes"
	"encoding/json"
	"strings"
)

type tokenUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

func requestStreamUsage(body []byte) []byte {
	var payload, options map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return body
	}
	if raw, exists := payload["stream_options"]; exists && json.Unmarshal(raw, &options) != nil {
		return body
	}
	if options == nil {
		options = make(map[string]json.RawMessage)
	}
	if _, exists := options["include_usage"]; exists {
		return body
	}
	options["include_usage"] = json.RawMessage("true")
	payload["stream_options"], _ = json.Marshal(options)
	encoded, _ := json.Marshal(payload)
	return encoded
}

type usageCapture struct {
	stream     bool
	linePrefix int
	envelope   usageEnvelope
	usage      tokenUsage
}

func (capture *usageCapture) Write(data []byte) (int, error) {
	length := len(data)
	if !capture.stream {
		capture.envelope.feed(data, &capture.usage)
		return length, nil
	}
	for len(data) > 0 {
		line, rest, ended := bytes.Cut(data, []byte{'\n'})
		for len(line) > 0 && capture.linePrefix >= 0 && capture.linePrefix < len("data:") {
			if line[0] != '\r' && line[0] == "data:"[capture.linePrefix] {
				capture.linePrefix++
			} else if line[0] != '\r' {
				capture.linePrefix = -1
			}
			line = line[1:]
		}
		if capture.linePrefix == len("data:") {
			capture.envelope.feed(line, &capture.usage)
			if ended {
				capture.envelope.feed([]byte{'\n'}, &capture.usage)
			}
		} else if ended && capture.linePrefix == 0 {
			capture.envelope = usageEnvelope{}
		}
		if ended {
			capture.linePrefix = 0
		}
		data = rest
	}
	return length, nil
}

type usageEnvelope struct {
	depth           int
	response        bool
	quoted, escaped bool
	name            [8]byte
	nameLen         int
	nameComplete    bool
	field           string
	captureDepth    int
	object          []byte
}

func (env *usageEnvelope) feed(data []byte, result *tokenUsage) {
	for _, ch := range data {
		if env.captureDepth != 0 && env.object != nil {
			if len(env.object) < 64<<10 {
				env.object = append(env.object, ch)
			} else {
				env.object = nil
			}
		}
		if env.quoted {
			switch {
			case env.escaped:
				env.escaped = false
			case ch == '\\':
				env.escaped = true
				env.nameLen = len(env.name) + 1
			case ch == '"':
				env.quoted = false
				env.nameComplete = true
			case env.nameLen < len(env.name):
				env.name[env.nameLen] = ch
				env.nameLen++
			case env.nameLen == len(env.name):
				env.nameLen++
			}
			continue
		}
		switch ch {
		case ' ', '\t', '\n', '\r':
			continue
		case ':':
			if env.nameComplete && env.nameLen <= len(env.name) && (env.depth == 1 || env.depth == 2 && env.response) {
				switch string(env.name[:env.nameLen]) {
				case "usage":
					env.field = "usage"
				case "response":
					env.field = "response"
				}
			}
			env.nameComplete = false
			continue
		case '"':
			env.quoted = true
			env.nameLen = 0
		case '{', '[':
			env.depth++
			if ch == '{' && env.field == "response" && env.depth == 2 {
				env.response = true
			}
			if ch == '{' && env.field == "usage" && env.captureDepth == 0 {
				env.captureDepth = env.depth
				env.object = append(env.object[:0], '{')
			}
		case '}', ']':
			if env.captureDepth != 0 && env.depth == env.captureDepth {
				var raw struct {
					tokenUsage
					Input  int64 `json:"input_tokens"`
					Output int64 `json:"output_tokens"`
				}
				if json.Unmarshal(env.object, &raw) == nil {
					if raw.PromptTokens == 0 {
						raw.PromptTokens = raw.Input
					}
					if raw.CompletionTokens == 0 {
						raw.CompletionTokens = raw.Output
					}
					if raw.TotalTokens == 0 {
						raw.TotalTokens = raw.PromptTokens + raw.CompletionTokens
					}
					if raw.TotalTokens > 0 {
						*result = raw.tokenUsage
					}
				}
				env.captureDepth = 0
			}
			if env.depth == 2 {
				env.response = false
			}
			if env.depth > 0 {
				env.depth--
			}
		}
		env.nameComplete = false
		env.field = ""
	}
}

func isEventStream(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream")
}
