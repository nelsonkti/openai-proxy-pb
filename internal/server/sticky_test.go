package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"openai-proxy/internal/config"
)

func TestStickyChatResponsesAndQuotaFailover(t *testing.T) {
	attempts := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			CacheKey string `json:"prompt_cache_key"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil || payload.CacheKey != "conversation" || request.URL.Path != "/v1/responses" || request.Header.Get("X-Proxy-Session-ID") != "" {
			t.Error("incorrect upstream payload, path or leaked session header", err)
		}
		key := request.Header.Get("Authorization")
		attempts <- key
		writer.Header().Set("Content-Type", "application/json")
		if request.Header.Get("X-Test-Exhausted") == key {
			writer.WriteHeader(429)
			io.WriteString(writer, `{"error":{"code":"insufficient_quota"}}`)
			return
		}
		io.WriteString(writer, `{"id":"resp_test","model":"chat","status":"completed","output":[]}`)
	}))
	defer upstream.Close()
	cfg := configForAdminUsageSync()
	cfg.Upstream.BaseURL = upstream.URL
	cfg.Keys = append(cfg.Keys, config.KeyConfig{ID: 2, UpstreamKey: "second"})
	service := newTestServerWithConfig(t, upstream, cfg)
	settings := httptest.NewRequest("PUT", "/admin/api/settings", strings.NewReader(`{"key_strategy":"sticky"}`))
	settings.Header.Set("X-Admin-Key", cfg.Admin.APIKey)
	result := httptest.NewRecorder()
	service.ServeHTTP(result, settings)
	if result.Code != 200 {
		t.Fatal(result.Body.String())
	}
	send := func(path, content, session, exhausted string) []string {
		t.Helper()
		request := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"chat","prompt_cache_key":"conversation",`+content+`}`))
		request.Header.Set("Authorization", "Bearer client")
		request.Header.Set("X-Proxy-Session-ID", session)
		request.Header.Set("X-Test-Exhausted", exhausted)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, request)
		if response.Code != 200 || len(attempts) == 0 {
			t.Fatalf("status=%d response=%s attempts=%d", response.Code, response.Body.String(), len(attempts))
		}
		var used []string
		for len(attempts) != 0 {
			used = append(used, <-attempts)
		}
		return used
	}
	first := send("/v1/chat/completions", `"messages":[{"role":"user","content":"first"}]`, "", "")[0]
	const content = `"input":"next turn"`
	if next := send("/v1/responses", content, "conversation", ""); len(next) != 1 || next[0] != first {
		t.Fatalf("chat and responses chose different keys: %q, %v", first, next)
	}
	failover := send("/v1/responses", content, "", first)
	if len(failover) != 2 || failover[0] != first || failover[1] == first {
		t.Fatalf("quota failover: first=%q, attempts=%v", first, failover)
	}
	if next := send("/v1/responses", content, "", ""); len(next) != 1 || next[0] != failover[1] {
		t.Fatalf("did not stay on the replacement key: %v", next)
	}
}

func TestStickyStreamingQuotaDisablesKey(t *testing.T) {
	var requestCount atomic.Int32
	attempts := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		key := request.Header.Get("Authorization")
		attempts <- key
		writer.Header().Set("Content-Type", "text/event-stream")
		if requestCount.Add(1) == 1 {
			_, _ = io.WriteString(writer, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"failed\",\"model\":\"chat\"}}\n\n")
			_, _ = io.WriteString(writer, "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"failed\",\"status\":\"failed\",\"error\":{\"code\":\"insufficient_quota\",\"message\":\"You have no credits remaining\"}}}\n\n")
			return
		}
		_, _ = io.WriteString(writer, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"success\",\"model\":\"chat\"}}\n\n")
		_, _ = io.WriteString(writer, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"success\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	defer upstream.Close()
	cfg := configForAdminUsageSync()
	cfg.KeyStrategy = "sticky"
	cfg.Upstream.BaseURL = upstream.URL
	cfg.Keys = append(cfg.Keys, config.KeyConfig{ID: 2, UpstreamKey: "second"})
	service := newTestServerWithConfig(t, upstream, cfg)

	send := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		request.Header.Set("Authorization", "Bearer client")
		request.Header.Set("X-Proxy-Session-ID", "conversation")
		response := httptest.NewRecorder()
		service.ServeHTTP(response, request)
		return response
	}

	first := send()
	firstKey := <-attempts
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "no credits remaining") {
		t.Fatalf("quota stream response: status=%d body=%q", first.Code, first.Body.String())
	}

	second := send()
	secondKey := <-attempts
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "[DONE]") {
		t.Fatalf("replacement stream response: status=%d body=%q", second.Code, second.Body.String())
	}
	if firstKey == secondKey {
		t.Fatalf("sticky route reused exhausted key %q", firstKey)
	}
	statuses := service.routes["client"].pool.Statuses()
	for _, status := range statuses {
		if !status.Enabled {
			return
		}
	}
	t.Fatalf("exhausted key remains enabled: %+v", statuses)
}
