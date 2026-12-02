package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestChatBridgeCachedTokens(t *testing.T) {
	for _, test := range []struct {
		name    string
		prompt  int
		details string
	}{
		{"short_prompt_miss", 10, `{"cached_tokens":0,"cache_write_tokens":0,"cache_write_tokens_details":{"ttl_12h_tokens":0,"ttl_30m_tokens":0}}`},
		{"partial_hit", 2500, `{"cached_tokens":2048}`},
		{"cached_tokens_absent", 2500, `{"cache_write_tokens":16}`},
		{"details_absent", 10, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			detailField := ""
			if test.details != "" {
				detailField = `,"input_tokens_details":` + test.details
			}
			upstream := fmt.Sprintf(`{"id":"resp_cache","status":"completed","usage":{"input_tokens":%d,"output_tokens":2,"total_tokens":%d%s}}`, test.prompt, test.prompt+2, detailField)
			check := func(t *testing.T, payload []byte) {
				t.Helper()
				var result struct{ Usage map[string]json.RawMessage }
				if err := json.Unmarshal(payload, &result); err != nil {
					t.Fatal(err)
				}
				if string(result.Usage["prompt_tokens"]) != fmt.Sprint(test.prompt) {
					t.Fatalf("unexpected prompt_tokens: %s", payload)
				}
				if _, leaked := result.Usage["input_tokens_details"]; leaked {
					t.Fatal("returned Responses field name in Chat usage")
				}
				details, present := result.Usage["prompt_tokens_details"]
				if present != (test.details != "") {
					t.Fatalf("unexpected prompt_tokens_details presence: %s", payload)
				}
				if present {
					var got, want map[string]any
					if err := json.Unmarshal(details, &got); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal([]byte(test.details), &want); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("prompt_tokens_details = %s, want %s", details, test.details)
					}
				}
			}
			t.Run("json", func(t *testing.T) {
				result, err := convertChatResult(strings.NewReader(upstream))
				if err != nil {
					t.Fatal(err)
				}
				payload, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				check(t, payload)
			})
			t.Run("stream", func(t *testing.T) {
				stream := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_cache\"}}\n\n" + "data: {\"type\":\"response.completed\",\"response\":" + upstream + "}\n\n"
				writer := httptest.NewRecorder()
				if err := convertChatStream(writer, strings.NewReader(stream), true); err != nil {
					t.Fatal(err)
				}
				frames := strings.Split(strings.TrimSpace(writer.Body.String()), "\n\n")
				if len(frames) < 2 || frames[len(frames)-1] != "data: [DONE]" {
					t.Fatalf("incomplete stream: %q", frames)
				}
				check(t, []byte(strings.TrimPrefix(frames[len(frames)-2], "data: ")))
			})
		})
	}
}
