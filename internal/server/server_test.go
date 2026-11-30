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
	return service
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
	if !strings.Contains(keyBody, "秘钥池管理") || !strings.Contains(keyBody, "运行日志") {
		t.Fatalf("key page missing navigation: %s", keyBody)
	}
	if strings.Contains(keyBody, "<h2>最近错误</h2>") || strings.Contains(keyBody, "/api/logs") {
		t.Fatalf("key page still contains logs section or loading: %s", keyBody)
	}
	if !strings.Contains(keyBody, "drawerShade") || !strings.Contains(keyBody, "openKeyDrawer") {
		t.Fatalf("key page missing drawer editing: %s", keyBody)
	}

	logsPage := httptest.NewRecorder()
	service.ServeHTTP(logsPage, httptest.NewRequest(http.MethodGet, "/admin/logs", nil))
	if logsPage.Code != http.StatusOK {
		t.Fatalf("logs page status = %d", logsPage.Code)
	}
	logsBody := logsPage.Body.String()
	if !strings.Contains(logsBody, "运行日志") || !strings.Contains(logsBody, "loadLogs") {
		t.Fatalf("logs page missing log content: %s", logsBody)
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
	authorizedLogs := httptest.NewRecorder()
	authorizedLogsRequest := httptest.NewRequest(http.MethodGet, "/admin/api/logs", nil)
	authorizedLogsRequest.AddCookie(login.Result().Cookies()[0])
	service.ServeHTTP(authorizedLogs, authorizedLogsRequest)
	if authorizedLogs.Code != http.StatusOK {
		t.Fatalf("authorized logs status = %d, body = %s", authorizedLogs.Code, authorizedLogs.Body.String())
	}
}
