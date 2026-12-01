package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"openai-proxy/internal/config"
)

func TestAutomaticCostsSyncAndPagination(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.URL.Query().Get("page") == "" {
			io.WriteString(writer, `{"data":[{"results":[{"amount":{"currency":"usd","value":0.0012},"api_key_id":"key_a"}]}],"has_more":true,"next_page":"second"}`)
		} else {
			io.WriteString(writer, `{"data":[{"results":[{"amount":{"currency":"usd","value":0.25},"api_key_id":null},{"amount":{"currency":"usd","value":0},"api_key_id":"key_b"}]}]}`)
		}
	}))
	defer upstream.Close()
	t.Setenv("OPENAI_COSTS_API_URL", upstream.URL)
	t.Setenv("OPENAI_ADMIN_API_KEY", "test-billing-key")
	service := newTestServerWithConfig(t, upstream, configForAdminUsageSync())
	var wait sync.WaitGroup
	for range 6 {
		wait.Go(func() {
			if err := service.syncOfficialCosts(context.Background(), true); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	snapshot := mustUsage(t, service.usage)
	zero, matched := snapshot.OfficialCostByKey["key_b"]
	if requests.Load() != 2 || snapshot.OfficialCostUSD != 0.2512 || snapshot.OfficialCostByKey["key_a"] != 0.0012 || !matched || zero != 0 {
		t.Fatalf("requests=%d, bill=%+v", requests.Load(), snapshot.officialUsageCost)
	}
	if err := service.syncOfficialCosts(context.Background(), false); err != nil || requests.Load() != 4 {
		t.Fatalf("manual refresh: %v, calls=%d", err, requests.Load())
	}
}

func TestIncompleteCostsPageIsNotAZeroBill(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":[],"has_more":true}`, `{"data":[],"has_more":true,"next_page":"again"}`} {
		upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { io.WriteString(writer, body) }))
		_, _, _, err := fetchOfficialCosts(context.Background(), upstream.Client(), upstream.URL, "admin-key", time.Now())
		upstream.Close()
		if err == nil {
			t.Errorf("accepted incomplete response: %s", body)
		}
	}
}

func TestUnsyncedUsageOmitsBillingTime(t *testing.T) {
	t.Setenv("OPENAI_ADMIN_API_KEY", "")
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	writer := httptest.NewRecorder()
	service.writeAdminUsage(writer)
	var data struct {
		Configured *bool                      `json:"official_cost_configured"`
		Usage      map[string]json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(writer.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data.Configured == nil || *data.Configured || data.Usage == nil || data.Usage["official_cost_synced_at"] != nil {
		t.Fatalf("unexpected billing state: %+v", data)
	}
}

func TestBillingKeyFromYAMLAndEnvironment(t *testing.T) {
	const fileKey = "test-file-credential"
	const envKey = "test-env-credential"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("OPENAI_ADMIN_API_KEY: "+fileKey+"\nproject_key: client\nkeys:\n  - upstream_key: upstream\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	service := newTestServerWithConfig(t, nil, cfg)
	for _, tc := range []struct{ name, env, want string }{
		{"file only", "", fileKey}, {"empty override", "  ", fileKey}, {"environment wins", envKey, envKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPENAI_ADMIN_API_KEY", tc.env)
			upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Authorization") != "Bearer "+tc.want {
					t.Error("wrong billing credential")
				}
				io.WriteString(writer, `{"data":[]}`)
			}))
			defer upstream.Close()
			t.Setenv("OPENAI_COSTS_API_URL", upstream.URL)
			writer := httptest.NewRecorder()
			service.writeAdminUsage(writer)
			body := writer.Body.String()
			if !strings.Contains(body, `"official_cost_configured":true`) || strings.Contains(body, fileKey) || strings.Contains(body, envKey) {
				t.Fatal("usage endpoint must report only billing credential availability")
			}
			if err := service.syncOfficialCosts(context.Background(), false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFetchOfficialCostsAggregatesMonthlyBuckets(t *testing.T) {
	var receivedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		receivedQuery = request.URL.Query()
		if request.Header.Get("Authorization") != "Bearer admin-key" {
			t.Fatalf("authorization = %q", request.Header.Get("Authorization"))
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"object":"page","data":[{"results":[{"amount":{"value":1.25,"currency":"usd"},"api_key_id":"key_a"},{"amount":{"value":0.75,"currency":"usd"},"api_key_id":"key_b"},{"amount":{"value":3,"currency":"cents"}}]}]}`)
	}))
	defer server.Close()

	total, byKey, syncedAt, err := fetchOfficialCosts(context.Background(), server.Client(), server.URL, "admin-key", time.Date(2026, 11, 30, 12, 0, 0, 0, time.FixedZone("CST", 8*60*60)))
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("total = %v", total)
	}
	if byKey["key_a"] != 1.25 || byKey["key_b"] != 0.75 {
		t.Fatalf("by key = %#v", byKey)
	}
	if syncedAt.IsZero() {
		t.Fatal("missing synced time")
	}
	if receivedQuery.Get("bucket_width") != "1d" || receivedQuery.Get("group_by[]") != "api_key_id" || receivedQuery.Get("limit") != "31" {
		t.Fatalf("query = %v", receivedQuery)
	}
	start, _ := time.ParseInLocation(time.RFC3339, "2026-11-01T00:00:00+08:00", time.FixedZone("CST", 8*60*60))
	if receivedQuery.Get("start_time") != "1793462400" || start.Unix() != 1793462400 {
		t.Fatalf("start_time = %q", receivedQuery.Get("start_time"))
	}
}

func TestUsageSyncKeepsPreviousOfficialCostOnFailure(t *testing.T) {
	tracker, err := newUsageTracker("")
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.db.Close()
	tracker.setOfficialCost(4.5, map[string]float64{"key_a": 4.5}, time.Date(2026, 11, 30, 1, 2, 3, 0, time.UTC), nil)
	tracker.setOfficialCost(0, nil, time.Time{}, context.Canceled)

	snapshot := mustUsage(t, tracker)
	if snapshot.OfficialCostUSD != 4.5 || snapshot.OfficialCostByKey["key_a"] != 4.5 {
		t.Fatalf("official cost was overwritten: %#v", snapshot)
	}
	if snapshot.OfficialCostError != context.Canceled.Error() {
		t.Fatalf("error = %q", snapshot.OfficialCostError)
	}
}

func TestAdminUsageSync(t *testing.T) {
	var oldURL, oldKey string
	oldURL, oldKey = lookupEnv(t, "OPENAI_COSTS_API_URL"), lookupEnv(t, "OPENAI_ADMIN_API_KEY")
	defer setOrUnsetEnv("OPENAI_COSTS_API_URL", oldURL)
	defer setOrUnsetEnv("OPENAI_ADMIN_API_KEY", oldKey)

	costsServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer admin-key" {
			t.Fatalf("authorization = %q", request.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(writer, `{"data":[{"results":[{"amount":{"value":2.5,"currency":"usd"},"api_key_id":"key_a"}]}]}`)
	}))
	defer costsServer.Close()
	if err := setenv("OPENAI_COSTS_API_URL", costsServer.URL); err != nil {
		t.Fatal(err)
	}
	if err := setenv("OPENAI_ADMIN_API_KEY", "admin-key"); err != nil {
		t.Fatal(err)
	}

	service := newTestServerWithConfig(t, costsServer, configForAdminUsageSync())
	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	service.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", login.Code, login.Body.String())
	}

	syncRecorder := httptest.NewRecorder()
	syncRequest := httptest.NewRequest(http.MethodPost, "/admin/api/usage/sync", nil)
	syncRequest.AddCookie(login.Result().Cookies()[0])
	service.ServeHTTP(syncRecorder, syncRequest)
	if syncRecorder.Code != http.StatusOK {
		t.Fatalf("sync status = %d, body = %s", syncRecorder.Code, syncRecorder.Body.String())
	}
	if snapshot := mustUsage(t, service.usage); snapshot.OfficialCostUSD != 2.5 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func lookupEnv(t *testing.T, key string) string {
	t.Helper()
	return os.Getenv(key)
}

func setenv(key, value string) error {
	return os.Setenv(key, value)
}

func setOrUnsetEnv(key, value string) {
	if value == "" {
		_ = os.Unsetenv(key)
		return
	}
	_ = os.Setenv(key, value)
}

func configForAdminUsageSync() config.Config {
	return config.Config{
		Admin: config.AdminConfig{Enabled: true, Path: "/admin", APIKey: "admin-secret"},
		Keys:  []config.KeyConfig{{ID: 1, Key: "client", UpstreamKey: "upstream", OpenAIKeyID: "key_a"}},
	}
}
