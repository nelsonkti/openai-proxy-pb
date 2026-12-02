package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBridgeChatRequest(t *testing.T) {
	body := `{"model":"test","messages":[{"role":"system","content":"instructions"},{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","detail":"low"}}]},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"rain"}],"max_completion_tokens":256,"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object"}}}],"tool_choice":{"type":"function","function":{"name":"weather"}},"response_format":{"type":"json_schema","json_schema":{"name":"result","schema":{"type":"object"},"strict":true}},"verbosity":"low","reasoning_effort":"low"}`
	converted, _, err := chatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var request jsonObject
	json.Unmarshal(converted, &request)
	items := request["input"].([]any)
	parts := items[1].(jsonObject)["content"].([]any)
	if items[0].(jsonObject)["role"] != "system" || parts[1].(jsonObject)["type"] != "input_image" || parts[1].(jsonObject)["detail"] != "low" || items[2].(jsonObject)["call_id"] != "call_1" || items[3].(jsonObject)["output"] != "rain" || request["max_output_tokens"] != 256.0 || request["tools"].([]any)[0].(jsonObject)["strict"] != false || request["tool_choice"].(jsonObject)["name"] != "weather" || request["text"].(jsonObject)["format"].(jsonObject)["strict"] != true || request["store"] != false {
		t.Fatal(string(converted))
	}
	for _, field := range []string{`"max_tokens":128,"max_completion_tokens":128`, `"max_tokens":"12"`, `"max_tokens":15`, `"n":2`, `"stop":"end"`, `"functions":[]`, `"stream_options":{"include_usage":true}`} {
		if _, _, err := chatRequest([]byte(`{"model":"test","messages":[{"role":"user","content":"hello"}],` + field + `}`)); err == nil {
			t.Fatalf("accepted %s", field)
		}
	}
}

func TestChatBridgeEndToEnd(t *testing.T) {
	const terminal = `{"id":"resp_1","model":"gpt-4o-mini","created_at":123,"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":11,"output_tokens":2,"total_tokens":13,"input_tokens_details":{"cached_tokens":3}}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/responses" || request.URL.Query().Get("trace") != "yes" || request.Header.Get("Authorization") != "Bearer upstream" {
			t.Errorf("wrong upstream route/auth")
		}
		var payload jsonObject
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload["max_output_tokens"] != 128.0 || payload["max_tokens"] != nil || payload["messages"] != nil || payload["stream_options"] != nil {
			t.Error(payload)
		}
		if payload["stream"] == true {
			writer.Header().Set("Content-Type", "text/event-stream")
			for _, event := range []string{`{"type":"response.created","response":{"id":"resp_1","model":"gpt-4o-mini","created_at":123}}`, `{"type":"response.output_text.delta","delta":"hello"}`, `{"type":"response.completed","response":` + terminal + `}`} {
				io.WriteString(writer, "data: "+event+"\r\n\r\n")
				writer.(http.Flusher).Flush()
			}
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		io.WriteString(writer, terminal)
	}))
	defer upstream.Close()
	settings := configForAdminUsageSync()
	settings.Upstream.BaseURL = upstream.URL
	service := newTestServerWithConfig(t, upstream, settings)
	downstream := httptest.NewServer(service.Handler())
	defer downstream.Close()
	for _, extra := range []string{"", `,"stream":true`, `,"stream":true,"stream_options":{"include_usage":true}`} {
		request, err := http.NewRequest("POST", downstream.URL+"/v1/chat/completions?trace=yes", strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"Hi"}],"max_tokens":128`+extra+`}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer client")
		response, err := downstream.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 {
			t.Fatal(response.Status, string(data), err)
		}
		raw := string(data)
		if extra == "" {
			if !strings.Contains(raw, `"object":"chat.completion"`) || !strings.Contains(raw, `"prompt_tokens":11`) || !strings.Contains(raw, `"content":"hello"`) {
				t.Fatal(raw)
			}
		} else if strings.Contains(raw, `response.completed`) || !strings.Contains(raw, `"object":"chat.completion.chunk"`) || !strings.Contains(raw, `"finish_reason":"stop"`) || !strings.HasSuffix(raw, "data: [DONE]\n\n") || strings.Contains(raw, `"prompt_tokens":11`) != strings.Contains(extra, "include_usage") {
			t.Fatal(raw)
		}
	}
	snapshot := mustUsage(t, service.usage)
	if snapshot.Total.Requests != 3 || snapshot.Total.TotalTokens != 39 || snapshot.LocalEstimate.Priced != 3 {
		t.Fatal(snapshot)
	}
}

func TestChatBridgeToolStreamAndTruncation(t *testing.T) {
	var stream strings.Builder
	for _, event := range []string{`{"type":"response.created","response":{"id":"resp","model":"m","created_at":1}}`, `{"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","call_id":"call_1","name":"weather"}}`, `{"type":"response.function_call_arguments.delta","output_index":3,"delta":"{}"}`, `{"type":"response.completed","response":{"id":"resp","status":"completed"}}`} {
		stream.WriteString("data: " + event + "\n\n")
	}
	writer := httptest.NewRecorder()
	if err := convertChatStream(writer, strings.NewReader(stream.String()), false); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{`"id":"call_1"`, `"index":0`, `"arguments":"{}"`, `"finish_reason":"tool_calls"`} {
		if !strings.Contains(writer.Body.String(), token) {
			t.Fatal(writer.Body.String())
		}
	}
	for _, raw := range []string{"data: [DONE]\n\n", "data: broken\n\n", strings.Split(stream.String(), `data: {"type":"response.completed"`)[0]} {
		writer := httptest.NewRecorder()
		if err := convertChatStream(writer, strings.NewReader(raw), false); err == nil || strings.Contains(writer.Body.String(), "[DONE]") {
			t.Fatal("incomplete stream signalled success")
		}
	}
	result, err := convertChatResult(strings.NewReader(`{"id":"resp","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`))
	if err != nil || result["choices"].([]jsonObject)[0]["finish_reason"] != "length" {
		t.Fatal(result, err)
	}
}

func TestChatBridgeErrorsAndNativeResponses(t *testing.T) {
	const native = `{"model":"test", "input":"hello","store":false}`
	const upstreamError = `{"error":{"message":"unsupported by this model","type":"invalid_request_error","param":"temperature","code":"unsupported_parameter"}}`
	const nativeResult = `{"id":"resp_native","output":[]}`
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}
		if request.URL.Path != "/v1/responses" {
			t.Error(request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		if string(body) == native {
			io.WriteString(writer, nativeResult)
			return
		}
		writer.WriteHeader(400)
		io.WriteString(writer, upstreamError)
	}))
	defer upstream.Close()
	settings := configForAdminUsageSync()
	settings.Upstream.BaseURL = upstream.URL
	service := newTestServerWithConfig(t, upstream, settings)
	for _, test := range []struct {
		path, body string
		status     int
		want       string
	}{
		{"/v1/chat/completions", `{"model":"test","messages":[{"role":"user","content":"hi"}],"n":2}`, 400, "only n=1"},
		{"/v1/chat/completions", `{"model":"test","messages":[{"role":"user","content":"hi"}],"temperature":0.3}`, 400, upstreamError},
		{"/v1/responses", native, 200, nativeResult},
	} {
		request := httptest.NewRequest("POST", test.path, strings.NewReader(test.body))
		request.Header.Set("Authorization", "Bearer client")
		writer := httptest.NewRecorder()
		service.ServeHTTP(writer, request)
		if writer.Code != test.status || !strings.Contains(writer.Body.String(), test.want) {
			t.Fatal(writer.Code, writer.Body.String())
		}
	}
	if requests != 2 || mustUsage(t, service.usage).Total.Requests != 2 {
		t.Fatal("unexpected upstream or billing count", requests)
	}
}
