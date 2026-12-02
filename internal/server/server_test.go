package server

import (
	"bufio"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"openai-proxy/internal/config"
)

func newTestServer(t *testing.T, upstream http.Handler) *Server {
	t.Helper()
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)
	cfg := config.Config{
		Upstream: config.UpstreamConfig{
			ChatProtocol:          "chat",
			BaseURL:               upstreamServer.URL,
			ConnectTimeout:        config.Duration(time.Second),
			RequestTimeout:        config.Duration(5 * time.Second),
			ResponseHeaderTimeout: config.Duration(time.Second),
			MaxIdleConns:          4,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       config.Duration(time.Second),
			TLSHandshakeTimeout:   config.Duration(time.Second),
			ExpectContinueTimeout: config.Duration(time.Second),
			MaxRetries:            1,
			RetryInitialBackoff:   config.Duration(time.Millisecond),
			RetryMaxBackoff:       config.Duration(time.Millisecond),
			RetryStatusCodes:      []int{503},
			UserAgent:             "test-client",
		},
		Keys: []config.KeyConfig{{Key: "client", UpstreamKey: "upstream"}},
	}
	return newTestServerWithConfig(t, upstreamServer, cfg)
}

func newTestServerWithConfig(t *testing.T, upstreamServer *httptest.Server, cfg config.Config) *Server {
	t.Helper()
	if err := cfg.SetDefaultsAndValidate(); err != nil {
		t.Fatal(err)
	}
	service, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	return service
}

func mustUsage(t *testing.T, tracker *usageTracker) usageSnapshot {
	t.Helper()
	snapshot, err := tracker.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestServeHTTPForwardsBodyAndAuth(t *testing.T) {
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get("Authorization"); got != "Bearer upstream" {
			t.Errorf("authorization = %q", got)
		}
		body, _ := io.ReadAll(request.Body)
		if string(body) != `{"model":"test","messages":[]}` {
			t.Errorf("body = %s", body)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"chatcmpl-test"}`))
	}))

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
	request.Header.Set("Authorization", "Bearer client")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID")
	}
}

func TestServeHTTPStreamsResponse(t *testing.T) {
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		flusher := writer.(http.Flusher)
		_, _ = writer.Write([]byte("data: first\n\n"))
		flusher.Flush()
		_, _ = writer.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"stream":true}`))
	request.Header.Set("Authorization", "Bearer client")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "data: [DONE]") {
		t.Fatalf("stream body = %q", recorder.Body.String())
	}
	reader := bufio.NewReader(strings.NewReader(recorder.Body.String()))
	line, err := reader.ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("first stream line = %q, err = %v", line, err)
	}
}

func TestServeHTTPRejectsUnknownKey(t *testing.T) {
	service := newTestServer(t, http.NotFoundHandler())
	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer wrong")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestServeHTTPRejectsDashboardEndpointsWithoutForwarding(t *testing.T) {
	forwarded := false
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		forwarded = true
		writer.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodGet, "/v1/dashboard/billing/subscription", nil)
	request.Header.Set("Authorization", "Bearer client")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if forwarded {
		t.Fatal("dashboard request was forwarded upstream")
	}
	if !strings.Contains(recorder.Body.String(), "dashboard and billing endpoints") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestServeHTTPUsesProjectKeyOutsideKeys(t *testing.T) {
	var calls int
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		_, _ = writer.Write([]byte(`{"ok":true}`))
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Upstream:   config.UpstreamConfig{BaseURL: upstreamServer.URL},
		ProjectKey: "project-demo",
		Keys:       []config.KeyConfig{{UpstreamKey: "upstream"}},
	})

	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set("Authorization", "Bearer project-demo")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || calls != 1 {
		t.Fatalf("status = %d, calls = %d", recorder.Code, calls)
	}
}

func TestAdminLoginSessionAndKeyModelTest(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/models/gpt-4o-mini" {
			t.Errorf("upstream path = %q", request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer upstream" {
			t.Errorf("upstream authorization = %q", got)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"gpt-4o-mini"}`))
	}))
	defer upstreamServer.Close()

	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{Key: "client", UpstreamKey: "upstream"}},
	})

	login := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	login.Header.Set("Content-Type", "application/json")
	loginRecorder := httptest.NewRecorder()
	service.ServeHTTP(loginRecorder, login)
	if loginRecorder.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", loginRecorder.Code, loginRecorder.Body.String())
	}
	cookies := loginRecorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != adminSessionCookie || cookies[0].Value == "" {
		t.Fatalf("login cookies = %+v", cookies)
	}

	statusRequest := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	statusRequest.AddCookie(cookies[0])
	statusRecorder := httptest.NewRecorder()
	service.ServeHTTP(statusRecorder, statusRequest)
	if statusRecorder.Code != http.StatusOK {
		t.Fatalf("status endpoint = %d, body = %s", statusRecorder.Code, statusRecorder.Body.String())
	}

	testRequest := httptest.NewRequest(http.MethodPost, "/admin/api/keys/1/test", strings.NewReader(`{"model":"gpt-4o-mini"}`))
	testRequest.Header.Set("Content-Type", "application/json")
	testRequest.AddCookie(cookies[0])
	testRecorder := httptest.NewRecorder()
	service.ServeHTTP(testRecorder, testRequest)
	if testRecorder.Code != http.StatusOK || !strings.Contains(testRecorder.Body.String(), `"ok":true`) {
		t.Fatalf("key test = %d, body = %s", testRecorder.Code, testRecorder.Body.String())
	}
}

func TestAdminKeyModelsListsSortedUniqueModels(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/models" {
			t.Fatalf("upstream path = %q", request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer upstream" {
			t.Fatalf("upstream authorization = %q", got)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"object":"list","data":[{"id":"gpt-z","owned_by":"openai"},{"id":"gpt-a"},{"id":"gpt-z","owned_by":"duplicate"},{"id":""}]}`))
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{ID: 7, Key: "client", UpstreamKey: "upstream"}},
	})

	unauthorized := httptest.NewRecorder()
	service.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/admin/api/keys/7/models", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", unauthorized.Code)
	}

	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", login.Code, login.Body.String())
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/admin/api/keys/7/models", nil)
	request.AddCookie(login.Result().Cookies()[0])
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("models status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if got, want := strings.TrimSpace(recorder.Body.String()), `{"models":[{"id":"gpt-a","owned_by":""},{"id":"gpt-z","owned_by":"openai"}],"ok":true}`; got != want {
		t.Fatalf("models body = %s, want %s", got, want)
	}
}

func TestAdminMutationsRequireAuthentication(t *testing.T) {
	service := newTestServerWithConfig(t, nil, config.Config{
		Admin: config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Keys:  []config.KeyConfig{{ID: 1, Key: "client", UpstreamKey: "upstream"}},
	})
	tests := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"status", http.MethodGet, "/admin/api/status", ""},
		{"usage", http.MethodGet, "/admin/api/usage", ""},
		{"logs", http.MethodGet, "/admin/api/logs", ""},
		{"create key", http.MethodPost, "/admin/api/keys", `{"upstream_key":"new-upstream"}`},
		{"update key", http.MethodPut, "/admin/api/keys/1", `{"name":"changed"}`},
		{"delete key", http.MethodDelete, "/admin/api/keys/1", ""},
		{"enable key", http.MethodPost, "/admin/api/keys/1/enable", ""},
		{"test key", http.MethodPost, "/admin/api/keys/1/test", `{"model":"gpt-4o-mini"}`},
		{"list models", http.MethodGet, "/admin/api/keys/1/models", ""},
		{"reset usage", http.MethodPost, "/admin/api/usage/reset", `{"key_ids":[1]}`},
		{"sync usage", http.MethodPost, "/admin/api/usage/sync", ""},
		{"update settings", http.MethodPut, "/admin/api/settings", `{"key_strategy":"weighted"}`},
		{"batch action", http.MethodPost, "/admin/api/keys/batch/action", `{"ids":[1],"action":"disable"}`},
		{"batch test", http.MethodPost, "/admin/api/keys/batch/test", `{"ids":[1]}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			service.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestAdminKeyCRUD(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"gpt-4o-mini"}`))
	}))
	defer upstreamServer.Close()

	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{Key: "client", UpstreamKey: "upstream"}},
	})

	login := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	login.Header.Set("Content-Type", "application/json")
	loginRecorder := httptest.NewRecorder()
	service.ServeHTTP(loginRecorder, login)
	if loginRecorder.Code != http.StatusOK {
		t.Fatalf("login status = %d", loginRecorder.Code)
	}
	cookie := loginRecorder.Result().Cookies()[0]

	create := httptest.NewRequest(http.MethodPost, "/admin/api/keys", strings.NewReader(`{"name":"备用账号","upstream_key":"upstream-two","strategy":"round_robin","proxies":["http://127.0.0.1:7890"],"weight":3,"enabled":true}`))
	create.Header.Set("Content-Type", "application/json")
	create.AddCookie(cookie)
	createRecorder := httptest.NewRecorder()
	service.ServeHTTP(createRecorder, create)
	if createRecorder.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRecorder.Code, createRecorder.Body.String())
	}

	status := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	status.AddCookie(cookie)
	statusRecorder := httptest.NewRecorder()
	service.ServeHTTP(statusRecorder, status)
	if statusRecorder.Code != http.StatusOK || !strings.Contains(statusRecorder.Body.String(), "upst...-two") {
		t.Fatalf("status = %d, body = %s", statusRecorder.Code, statusRecorder.Body.String())
	}

	update := httptest.NewRequest(http.MethodPut, "/admin/api/keys/2", strings.NewReader(`{"name":"备用账号-更新","weight":2,"enabled":true}`))
	update.Header.Set("Content-Type", "application/json")
	update.AddCookie(cookie)
	updateRecorder := httptest.NewRecorder()
	service.ServeHTTP(updateRecorder, update)
	if updateRecorder.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updateRecorder.Code, updateRecorder.Body.String())
	}
	if got := service.configSnapshot().Keys[1]; got.Name != "备用账号-更新" || got.UpstreamKey != "upstream-two" || len(got.Proxies) != 1 {
		t.Fatalf("partial update changed preserved fields: %+v", got)
	}

	delete := httptest.NewRequest(http.MethodDelete, "/admin/api/keys/2", nil)
	delete.AddCookie(cookie)
	deleteRecorder := httptest.NewRecorder()
	service.ServeHTTP(deleteRecorder, delete)
	if deleteRecorder.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", deleteRecorder.Code, deleteRecorder.Body.String())
	}
}

func TestAdminPagesSeparateKeyManagementAndLogs(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"gpt-4o-mini"}`))
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{Key: "client", UpstreamKey: "upstream"}},
	})

	keyPage := httptest.NewRecorder()
	service.ServeHTTP(keyPage, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if keyPage.Code != http.StatusOK {
		t.Fatalf("key page status = %d", keyPage.Code)
	}
	keyBody := keyPage.Body.String()
	if !strings.Contains(keyBody, "管理员秘钥") || strings.Contains(keyBody, "秘钥池管理") || strings.Contains(keyBody, "drawerShade") {
		t.Fatalf("unauthorized key page exposed management UI: %s", keyBody)
	}

	logsPage := httptest.NewRecorder()
	service.ServeHTTP(logsPage, httptest.NewRequest(http.MethodGet, "/admin/logs", nil))
	if logsPage.Code != http.StatusOK {
		t.Fatalf("logs page status = %d", logsPage.Code)
	}
	logsBody := logsPage.Body.String()
	if !strings.Contains(logsBody, "管理员秘钥") || strings.Contains(logsBody, "运行日志") || strings.Contains(logsBody, "loadLogs") || strings.Contains(logsBody, "requestLedger") {
		t.Fatalf("unauthorized logs page exposed management UI: %s", logsBody)
	}

	unauthorizedLogs := httptest.NewRecorder()
	service.ServeHTTP(unauthorizedLogs, httptest.NewRequest(http.MethodGet, "/admin/api/logs", nil))
	if unauthorizedLogs.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized logs status = %d, body = %s", unauthorizedLogs.Code, unauthorizedLogs.Body.String())
	}

	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0]

	authorizedKeyPage := httptest.NewRecorder()
	authorizedKeyRequest := httptest.NewRequest(http.MethodGet, "/admin", nil)
	authorizedKeyRequest.AddCookie(cookie)
	service.ServeHTTP(authorizedKeyPage, authorizedKeyRequest)
	keyPageBody := authorizedKeyPage.Body.String()
	if authorizedKeyPage.Code != http.StatusOK || !strings.Contains(keyPageBody, "秘钥池管理") || !strings.Contains(keyPageBody, "drawerShade") || !strings.Contains(keyPageBody, ".drawerShade{position:fixed") || !strings.Contains(keyPageBody, ".drawer{position:relative") || !strings.Contains(keyPageBody, ".drawerShade.hidden{display:none!important}") {
		t.Fatalf("authorized key page missing management UI: %d/%s", authorizedKeyPage.Code, authorizedKeyPage.Body.String())
	}

	authorizedLogsPage := httptest.NewRecorder()
	authorizedLogsRequestPage := httptest.NewRequest(http.MethodGet, "/admin/logs", nil)
	authorizedLogsRequestPage.AddCookie(cookie)
	service.ServeHTTP(authorizedLogsPage, authorizedLogsRequestPage)
	if authorizedLogsPage.Code != http.StatusOK || !strings.Contains(authorizedLogsPage.Body.String(), "运行日志") || !strings.Contains(authorizedLogsPage.Body.String(), "loadLogs") || !strings.Contains(authorizedLogsPage.Body.String(), adminLedgerSection) || !strings.Contains(authorizedLogsPage.Body.String(), adminLedgerScript) {
		t.Fatalf("authorized logs page missing log content: %d/%s", authorizedLogsPage.Code, authorizedLogsPage.Body.String())
	}

	authorizedLogs := httptest.NewRecorder()
	authorizedLogsRequest := httptest.NewRequest(http.MethodGet, "/admin/api/logs", nil)
	authorizedLogsRequest.AddCookie(cookie)
	service.ServeHTTP(authorizedLogs, authorizedLogsRequest)
	if authorizedLogs.Code != http.StatusOK {
		t.Fatalf("authorized logs status = %d, body = %s", authorizedLogs.Code, authorizedLogs.Body.String())
	}
}

func TestUsageStatsTrackUpstreamResponseAndReset(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"chatcmpl-test","usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`))
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Upstream: config.UpstreamConfig{ChatProtocol: "chat", BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{ID: 4, Name: "主账号", Key: "client", UpstreamKey: "upstream"}},
	})

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
	request.Header.Set("Authorization", "Bearer client")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("proxy status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	status := mustUsage(t, service.usage)
	if status.Total.Requests != 1 || status.Total.PromptTokens != 11 || status.Total.CompletionTokens != 7 || status.Total.TotalTokens != 18 {
		t.Fatalf("usage total = %+v", status.Total)
	}
	if got := status.Keys["4"]; got.TotalTokens != 18 || got.Requests != 1 {
		t.Fatalf("usage key = %+v", got)
	}

	if err := service.usage.resetKeys(nil); err != nil {
		t.Fatal(err)
	}
	status = mustUsage(t, service.usage)
	if status.Total != (usageTotals{}) || len(status.Keys) != 0 {
		t.Fatalf("usage after reset = %+v", status)
	}
}

func TestAdminBatchKeyActionsAndTests(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/models/gpt-4o-mini" {
			t.Fatalf("test path = %s", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"id":"gpt-4o-mini"}`))
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret", TestModel: "gpt-4o-mini"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys: []config.KeyConfig{
			{ID: 1, Name: "一号", Key: "client", UpstreamKey: "upstream-one"},
			{ID: 2, Name: "二号", Key: "client", UpstreamKey: "upstream-two"},
		},
	})

	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0]

	action := httptest.NewRecorder()
	actionRequest := httptest.NewRequest(http.MethodPost, "/admin/api/keys/batch/action", strings.NewReader(`{"ids":[1,2,2],"action":"disable"}`))
	actionRequest.AddCookie(cookie)
	service.ServeHTTP(action, actionRequest)
	if action.Code != http.StatusOK || !strings.Contains(action.Body.String(), `"updated_ids":[1,2]`) {
		t.Fatalf("batch action status = %d, body = %s", action.Code, action.Body.String())
	}
	for _, key := range service.configSnapshot().Keys {
		if !key.Disabled {
			t.Fatalf("key %d was not disabled", key.ID)
		}
	}

	testRecorder := httptest.NewRecorder()
	testRequest := httptest.NewRequest(http.MethodPost, "/admin/api/keys/batch/test", strings.NewReader(`{"ids":[1,2]}`))
	testRequest.AddCookie(cookie)
	service.ServeHTTP(testRecorder, testRequest)
	if testRecorder.Code != http.StatusOK || strings.Count(testRecorder.Body.String(), `"ok":true`) < 2 {
		t.Fatalf("batch test status = %d, body = %s", testRecorder.Code, testRecorder.Body.String())
	}
}

func TestAdminKeyTestUsesDefaultModel(t *testing.T) {
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/models/default-model" {
			t.Fatalf("test path = %s", request.URL.Path)
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		Admin:    config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret", TestModel: "default-model"},
		Upstream: config.UpstreamConfig{BaseURL: upstreamServer.URL},
		Keys:     []config.KeyConfig{{ID: 1, Key: "client", UpstreamKey: "upstream"}},
	})

	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d", login.Code)
	}

	testRecorder := httptest.NewRecorder()
	testRequest := httptest.NewRequest(http.MethodPost, "/admin/api/keys/1/test", strings.NewReader(`{}`))
	testRequest.AddCookie(login.Result().Cookies()[0])
	service.ServeHTTP(testRecorder, testRequest)
	if testRecorder.Code != http.StatusOK || !strings.Contains(testRecorder.Body.String(), `"model":"default-model"`) {
		t.Fatalf("test status = %d, body = %s", testRecorder.Code, testRecorder.Body.String())
	}
}

func TestServeHTTPTracksStreamingUsage(t *testing.T) {
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"choices\":[]}\n\n")
		_, _ = io.WriteString(writer, "data: {\"usage\":{\"prompt_tokens\":13,\"completion_tokens\":5,\"total_tokens\":18}}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	}))

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"stream":true}`))
	request.Header.Set("Authorization", "Bearer client")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	usage := mustUsage(t, service.usage)
	if usage.Total.PromptTokens != 13 || usage.Total.CompletionTokens != 5 || usage.Total.TotalTokens != 18 {
		t.Fatalf("stream usage = %+v", usage.Total)
	}
}

func TestAdminUsagePageAndPerKeyReset(t *testing.T) {
	service := newTestServerWithConfig(t, nil, config.Config{
		Admin: config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Keys: []config.KeyConfig{
			{ID: 1, Key: "client", UpstreamKey: "upstream-one", UsageResetDay: 5},
			{ID: 2, Key: "client", UpstreamKey: "upstream-two", UsageResetDay: 20},
		},
	})
	page := httptest.NewRecorder()
	service.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/admin/usage", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "管理员秘钥") || strings.Contains(page.Body.String(), "每月第几日") {
		t.Fatalf("unauthorized usage page exposed management UI: %d/%s", page.Code, page.Body.String())
	}
	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]
	authorizedPage := httptest.NewRecorder()
	authorizedPageRequest := httptest.NewRequest(http.MethodGet, "/admin/usage", nil)
	authorizedPageRequest.AddCookie(cookie)
	service.ServeHTTP(authorizedPage, authorizedPageRequest)
	if authorizedPage.Code != http.StatusOK || !strings.Contains(authorizedPage.Body.String(), "每月第几日") || !strings.Contains(authorizedPage.Body.String(), "清零选中") {
		t.Fatalf("authorized usage page missing content: %d/%s", authorizedPage.Code, authorizedPage.Body.String())
	}
	usage := httptest.NewRecorder()
	usageRequest := httptest.NewRequest(http.MethodGet, "/admin/api/usage", nil)
	usageRequest.AddCookie(cookie)
	service.ServeHTTP(usage, usageRequest)
	if usage.Code != http.StatusOK || !strings.Contains(usage.Body.String(), `"reset_day":5`) || !strings.Contains(usage.Body.String(), `"reset_day":20`) {
		t.Fatalf("usage status/body = %d/%s", usage.Code, usage.Body.String())
	}
	if _, err := service.usage.record(1, tokenUsage{3, 2, 5}, billingRequest{}); err != nil {
		t.Fatal(err)
	}
	reset := httptest.NewRecorder()
	resetRequest := httptest.NewRequest(http.MethodPost, "/admin/api/usage/reset", strings.NewReader(`{"key_ids":[1,999]}`))
	resetRequest.AddCookie(cookie)
	service.ServeHTTP(reset, resetRequest)
	if reset.Code != http.StatusOK || !strings.Contains(reset.Body.String(), `"reset_ids":[1]`) || !strings.Contains(reset.Body.String(), `"missing_ids":[999]`) {
		t.Fatalf("reset status/body = %d/%s", reset.Code, reset.Body.String())
	}
	if snapshot := mustUsage(t, service.usage); snapshot.Keys["1"] != (usageTotals{}) {
		t.Fatalf("key 1 was not reset: %#v", snapshot)
	}
}

func TestServeHTTPRoutesByModelBeforeWeight(t *testing.T) {
	var selectedAuth string
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		selectedAuth = request.Header.Get("Authorization")
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"ok":true}`)
	}))
	defer upstreamServer.Close()
	service := newTestServerWithConfig(t, upstreamServer, config.Config{
		KeyStrategy: "weighted",
		Upstream:    config.UpstreamConfig{ChatProtocol: "chat", BaseURL: upstreamServer.URL},
		Keys: []config.KeyConfig{
			{ID: 1, Key: "client", UpstreamKey: "image-key", Models: []string{"gpt-image-*"}, Weight: 100},
			{ID: 2, Key: "client", UpstreamKey: "text-key", Models: []string{"gpt-4o*"}, Weight: 1},
		},
	})
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o-mini","messages":[]}`))
	request.Header.Set("Authorization", "Bearer client")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || selectedAuth != "Bearer text-key" {
		t.Fatalf("text model route = status %d, auth %q", recorder.Code, selectedAuth)
	}
	unsupported := httptest.NewRecorder()
	unsupportedRequest := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"text-embedding-3-small"}`))
	unsupportedRequest.Header.Set("Authorization", "Bearer client")
	service.ServeHTTP(unsupported, unsupportedRequest)
	if unsupported.Code != http.StatusServiceUnavailable || !strings.Contains(unsupported.Body.String(), "model_not_supported") {
		t.Fatalf("unsupported model = status %d, body %s", unsupported.Code, unsupported.Body.String())
	}
}
