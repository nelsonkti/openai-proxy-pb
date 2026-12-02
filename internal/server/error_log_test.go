package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"openai-proxy/internal/config"
)

func TestErrorLogSurvivesRestartAndReset(t *testing.T) {
	settings := configForAdminUsageSync()
	settings.SourcePath = filepath.Join(t.TempDir(), "config.yaml")
	settings.Keys[0].Name = "snapshot name"
	service, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	for number := 0; number < 201; number++ {
		service.recordError(errorEvent{KeyID: 1, KeyName: settings.Keys[0].Name, RequestID: fmt.Sprintf("event-%d", number), Message: "failure: " + settings.Keys[0].UpstreamKey})
	}
	if err := service.usage.resetKeys([]int{1}); err != nil {
		t.Fatal(err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	settings.Keys[0].Name = "renamed"
	restarted, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	events, err := restarted.usage.listErrors()
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 200 || events[0].RequestID != "event-200" || events[199].RequestID != "event-1" || events[0].KeyName != "snapshot name" || strings.Contains(events[0].Message, settings.Keys[0].UpstreamKey) {
		t.Fatalf("unexpected stored errors: %d, first: %+v", len(events), events[0])
	}
}

func TestDownstreamCodexRestrictionWithoutCode(t *testing.T) {
	const english = "This organization cannot be used for Codex usage because it is enrolled in the monthly API Credits benefit with ChatGPT subscriptions. To enable Codex usage, an Organization Owner must cancel the benefit on https://billing.example.test/private."
	for _, tc := range []struct {
		name, path, body string
		translate        bool
	}{
		{"responses", "/v1/responses", `{"error":{"message":"` + english + `"}}`, true},
		{"chat", "/v1/chat/completions", "status_code=400, " + english, true},
		{"ordinary", "/v1/responses", `{"error":{"message":"Invalid input"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(400)
				io.WriteString(writer, tc.body)
			}))
			request := httptest.NewRequest("POST", tc.path, strings.NewReader(`{"model":"test","stream":true}`))
			request.Header.Set("Authorization", "Bearer client")
			writer := httptest.NewRecorder()
			service.ServeHTTP(writer, request)
			body := writer.Body.String()
			if writer.Code != 400 {
				t.Fatal(writer.Code)
			}
			if !tc.translate {
				if body != tc.body {
					t.Fatal(body)
				}
				return
			}
			var result struct {
				Error struct{ Code, Message string }
			}
			if json.Unmarshal(writer.Body.Bytes(), &result) != nil || result.Error.Code != codexRestrictionCode || result.Error.Message != upstreamErrorHint(codexRestrictionCode) || strings.Contains(body, "billing.example.test") || strings.Contains(body, "This organization") {
				t.Fatal(body)
			}
		})
	}
}

func TestErrorKeyAttributionAndProbeScope(t *testing.T) {
	const restricted = "codex_byok_restricted_by_api_credit_promo"
	const blockedKey = "sk-demo-restricted-1234"
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/models/test":
			io.WriteString(writer, `{"id":"test"}`)
		case "/v1/responses":
			if request.Header.Get("Authorization") != "Bearer "+blockedKey {
				io.WriteString(writer, `{"id":"resp_ok","status":"completed","usage":{"input_tokens":4,"output_tokens":1,"total_tokens":5}}`)
				return
			}
			writer.WriteHeader(400)
			fmt.Fprintf(writer, `{"error":{"code":%q,"message":%q}}`, restricted, "example redaction "+blockedKey)
		default:
			t.Error("unexpected path", request.URL.Path)
			writer.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	settings := configForAdminUsageSync()
	settings.Upstream.BaseURL = upstream.URL
	settings.Keys = append(settings.Keys, config.KeyConfig{ID: 7, Name: "promo", UpstreamKey: blockedKey, Models: []string{"test"}})
	service := newTestServerWithConfig(t, upstream, settings)
	post := func(path, body string, admin bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", path, strings.NewReader(body))
		if admin {
			request.Header.Set("X-Admin-Key", "admin-secret")
		} else {
			request.Header.Set("Authorization", "Bearer client")
		}
		writer := httptest.NewRecorder()
		service.ServeHTTP(writer, request)
		return writer
	}
	for _, id := range []int{1, 7} {
		for _, mode := range []string{"visibility", "responses"} {
			writer := post(fmt.Sprintf("/admin/api/keys/%d/test", id), fmt.Sprintf(`{"mode":%q,"model":"test"}`, mode), true)
			var result struct {
				OK       bool
				Status   int
				Mode     string
				Response string
			}
			if writer.Code != 200 || json.Unmarshal(writer.Body.Bytes(), &result) != nil || result.Mode != mode || result.OK != (mode == "visibility" || id == 1) {
				t.Fatal(writer.Code, writer.Body.String())
			}
			if !result.OK && result.Response != "当前密钥暂时无法用于 Codex 客户端。你可以换用支持 Codex Cli 或者CC GUI，或联系管理员获取帮助。" {
				t.Fatal(result.Response)
			}
		}
	}
	failed := post("/v1/responses", `{"model":"test","input":"hi"}`, false)
	if failed.Code != 400 || strings.Contains(failed.Body.String(), "example redaction") || !strings.Contains(failed.Body.String(), upstreamErrorHint(restricted)) {
		t.Fatal(failed.Code)
	}
	requestID := failed.Header().Get("X-Request-ID")
	events, err := service.usage.listErrors()
	if err != nil || len(events) != 2 {
		t.Fatal(events, err)
	}
	for _, event := range events {
		if event.KeyID != 7 || event.KeyName != "promo" || event.Model != "test" || event.Status != 400 || !strings.Contains(event.Message, restricted) || strings.Contains(event.Message, blockedKey) || event.Hint != "当前密钥暂时无法用于 Codex 客户端。你可以换用支持 Codex Cli 或者CC GUI，或联系管理员获取帮助。" {
			t.Fatal(event)
		}
	}
	if events[0].RequestID != requestID {
		t.Fatal(events[0])
	}
	entries, err := service.usage.recentRequests(0)
	if err != nil || len(entries) != 3 || entries[0].RequestID != requestID || entries[0].KeyID != 7 {
		t.Fatal(entries, err)
	}
	if entries[0].Pricing != "priced" || entries[0].Amount == nil || *entries[0].Amount != 0 || mustUsage(t, service.usage).EstimatesByKey["7"] != (localEstimate{Priced: 2}) {
		t.Fatal(entries[0])
	}
	invalid := post("/v1/chat/completions", `{"model":"test","messages":[]}`, false)
	events, err = service.usage.listErrors()
	if err != nil || invalid.Code != 400 || events[0].KeyID != 0 {
		t.Fatal(invalid.Code, events, err)
	}
}
