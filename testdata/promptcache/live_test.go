package promptcache

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func chatEndpoint(address string) (string, error) {
	endpoint, err := url.Parse(strings.TrimSpace(address))
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.User != nil {
		return "", fmt.Errorf("endpoint 必须是有效的 HTTP(S) 地址")
	}
	switch strings.TrimSuffix(endpoint.Path, "/") {
	case "", "/v1", "/v1/chat/completions":
		endpoint.Path = "/v1/chat/completions"
	default:
		return "", fmt.Errorf("此测试仅支持 Chat 接口，请填写服务根地址或 /v1/chat/completions")
	}
	return endpoint.String(), nil
}

func TestLivePromptCache(t *testing.T) {
	var connection struct {
		Endpoint string `json:"endpoint"`
		Key      string `json:"key"`
	}

	data, err := os.ReadFile("connection.local.json")
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(data, &connection) != nil || connection.Endpoint == "" || connection.Key == "" {
		t.Fatal("connection.local.json 必须包含 endpoint 和 key")
	}
	endpoint, err := chatEndpoint(connection.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"model": "gpt-4o-mini", "stream": false, "max_completion_tokens": 16,
		"prompt_cache_key": "promptcache-live-v1",
		"messages":         []map[string]string{{"role": "user", "content": strings.Repeat(" reference", 2500) + "\n只回复 OK"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for attempt := 1; attempt <= 2; attempt++ {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+connection.Key)
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("第 %d 次请求失败：%v", attempt, err)
		}
		var result struct {
			Object string `json:"object"`
			Usage  *struct {
				Prompt  int `json:"prompt_tokens"`
				Details *struct {
					Cached *int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		requestID := response.Header.Get("X-Request-ID")
		err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result)
		response.Body.Close()
		if response.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("第 %d 次：HTTP %d，request_id=%s，JSON 错误=%v", attempt, response.StatusCode, requestID, err)
		}
		if result.Usage == nil {
			t.Fatalf("第 %d 次：request_id=%s，POST %s 返回 HTTP 200，但没有 usage（object=%q）；不能据此判断缓存命中", attempt, requestID, request.URL.Path, result.Object)
		}
		if result.Usage.Details == nil {
			t.Fatalf("第 %d 次：request_id=%s，prompt_tokens=%d，但没有 usage.prompt_tokens_details", attempt, requestID, result.Usage.Prompt)
		}
		cached := result.Usage.Details.Cached
		if cached == nil {
			t.Fatalf("第 %d 次：request_id=%s，缺少有效的 usage.prompt_tokens_details.cached_tokens", attempt, requestID)
		}
		t.Logf("第 %d 次：request_id=%s prompt_tokens=%d cached_tokens=%d", attempt, requestID, result.Usage.Prompt, *cached)
		if result.Usage.Prompt < 2000 || *cached < 0 || *cached > result.Usage.Prompt {
			t.Fatal("用量与长前缀测试不符")
		}
		if attempt == 1 {
			time.Sleep(2 * time.Second)
		} else if *cached == 0 {
			t.Log("第二次未命中缓存（字段存在）；可以用两次请求 ID 在运行日志中核对上游 Key。")
		}
	}
}

func TestChatEndpoint(t *testing.T) {
	const base = "http://127.0.0.1:8189"
	for _, path := range []string{"", "/", "/v1", "/v1/", "/v1/chat/completions", "/v1/chat/completions/"} {
		got, err := chatEndpoint(base + path)
		if got != base+"/v1/chat/completions" || err != nil {
			t.Errorf("path=%q: got %q, err=%v", path, got, err)
		}
	}
	for _, path := range []string{"/v1/responses", "/healthz"} {
		if _, err := chatEndpoint(base + path); err == nil {
			t.Errorf("unexpectedly accepted path %q", path)
		}
	}
}
