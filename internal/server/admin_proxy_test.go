package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"openai-proxy/internal/config"
)

func TestAdminProxyEditorRoundTrip(t *testing.T) {
	cfg := configForAdminUsageSync()
	cfg.SourcePath = filepath.Join(t.TempDir(), "config.yaml")
	const first = "http://private-user:private-password@host.test:8000"
	const second = "http://host.test:8000/private-path?token=private-token"
	cfg.Keys[0].Strategy, cfg.Keys[0].Proxies = "failover", []string{first, second}
	service := newTestServerWithConfig(t, nil, cfg)
	call := func(method, path, body string, authorized bool, want int) string {
		t.Helper()
		request := httptest.NewRequest(method, "/admin/api/keys/"+path, strings.NewReader(body))
		if authorized {
			request.Header.Set("X-Admin-Key", "admin-secret")
		}
		writer := httptest.NewRecorder()
		service.ServeHTTP(writer, request)
		if writer.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, writer.Code, want)
		}
		return writer.Body.String()
	}
	call("GET", "1/proxy", "", false, 401)
	call("GET", "42/proxy", "", true, 404)
	body := call("GET", "1/proxy", "", true, 200)
	if strings.Contains(body, "private-") {
		t.Fatal("proxy editor exposed a private URL component")
	}
	var editor proxyEditor
	if err := json.Unmarshal([]byte(body), &editor); err != nil || editor.Strategy != "failover" || len(editor.Proxies) != 2 || editor.Proxies[0] == editor.Proxies[1] || !strings.Contains(editor.Proxies[0], "host.test:8000") {
		t.Fatalf("unexpected editor: %s", body)
	}
	call("PUT", "1", `{"proxy_changed":true,"proxy":"[保留 #1:1] http://other.test:8000"}`, true, 400)
	slices.Reverse(editor.Proxies)
	update, err := json.Marshal(adminKeyPayload{proxyEditor: editor, ProxyChanged: true})
	if err != nil {
		t.Fatal(err)
	}
	call("PUT", "1", string(update), true, 200)
	saved, err := config.Load(cfg.SourcePath)
	if err != nil || !slices.Equal(saved.Keys[0].Proxies, []string{second, first}) || saved.Keys[0].Strategy != "failover" {
		t.Fatal("round trip changed saved credentials, order or strategy", err)
	}
	call("PUT", "1", `{"proxy_changed":true,"proxy":"http://127.0.0.1:7890","strategy":"fixed"}`, true, 200)
	call("PUT", "1", `{"name":"renamed","proxy_changed":false,"proxy":""}`, true, 200)
	body = call("GET", "1/proxy", "", true, 200)
	if err := json.Unmarshal([]byte(body), &editor); err != nil || editor.Proxy != "http://127.0.0.1:7890" || editor.Strategy != "fixed" || len(editor.Proxies) != 0 {
		t.Fatal(body)
	}
}

func TestProxyEditorBrowser(t *testing.T) {
	if os.Getenv("KEY_EDITOR_BROWSER_TEST") != "1" {
		t.Skip("opt-in Playwright browser test")
	}
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	command := exec.CommandContext(t.Context(), "node", "testdata/proxy_editor_browser.cjs", server.URL)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("browser test: %v\n%s", err, output)
	}
}
