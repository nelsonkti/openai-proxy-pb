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
	billing    billingRequest
}

func (capture *usageCapture) Write(data []byte) (int, error) {
	length := len(data)
	if !capture.stream {
		capture.envelope.feed(data, capture)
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
			capture.envelope.feed(line, capture)
			if ended {
				capture.envelope.feed([]byte{'\n'}, capture)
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
	name            [12]byte
	nameLen         int
	nameComplete    bool
	field           string
	captureDepth    int
	object          []byte
	reading         string
	value           []byte
}

func (env *usageEnvelope) feed(data []byte, capture *usageCapture) {
	for _, ch := range data {
		if env.captureDepth != 0 && env.object != nil {
			if len(env.object) < 64<<10 {
				env.object = append(env.object, ch)
			} else {
				env.object = nil
			}
		}
		if env.quoted {
			if env.reading != "" {
				if len(env.value) < 256 {
					env.value = append(env.value, ch)
				} else {
					env.reading = ""
				}
			}
			switch {
			case env.escaped:
				env.escaped = false
			case ch == '\\':
				env.escaped = true
				env.nameLen = len(env.name) + 1
			case ch == '"':
				if env.reading != "" {
					var value string
					if json.Unmarshal(env.value, &value) == nil && value != "" {
						switch env.reading {
						case "model":
							capture.billing.Model = value
						case "service_tier":
							capture.billing.Tier = value
						case "status":
							if value == "failed" || value == "cancelled" {
								capture.billing.Failed = true
							}
						case "type":
							if value == "response.failed" || value == "error" {
								capture.billing.Failed = true
							}
						}
					}
					env.reading = ""
				}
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
				case "model":
					env.field = "model"
				case "service_tier":
					env.field = "service_tier"
				case "status":
					env.field = "status"
				case "error":
					env.field = "error"
				case "type":
					if capture.stream && env.depth == 1 {
						env.field = "type"
					}
				}
			}
			env.nameComplete = false
			continue
		case '"':
			if env.field == "model" || env.field == "service_tier" || env.field == "status" || env.field == "type" {
				env.reading = env.field
				env.value = append(env.value[:0], '"')
			}
			env.quoted = true
			env.nameLen = 0
		case '{', '[':
			if ch == '{' && env.field == "error" {
				capture.billing.Failed = true
			}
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
				capture.readUsage(env.object)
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
