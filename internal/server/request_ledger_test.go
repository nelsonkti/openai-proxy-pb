package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"openai-proxy/internal/config"
)

func TestLocalBillingJSONAndStream(t *testing.T) {
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/v1/responses" {
			writer.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(writer, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-4o-mini-2024-07-18\",\"service_tier\":\"default\",\"usage\":{\"input_tokens\":100,\"input_tokens_details\":{\"cached_tokens\":40},\"output_tokens\":10}}}\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(writer, `{"model":"gpt-4o-mini-2024-07-18","usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":40}}}`)
	}))
	for _, endpoint := range []string{"/v1/chat/completions", "/v1/responses"} {
		request := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"stream":`+map[bool]string{true: "true", false: "false"}[endpoint == "/v1/responses"]+`,"model":"requested-alias"}`))
		request.Header.Set("Authorization", "Bearer client")
		writer := httptest.NewRecorder()
		service.ServeHTTP(writer, request)
		if writer.Code != 200 {
			t.Fatal(writer.Code)
		}
	}
	snapshot := mustUsage(t, service.usage)
	if snapshot.LocalEstimate != (localEstimate{NanoUSD: 36000, Priced: 2}) || snapshot.EstimatesByKey["1"] != snapshot.LocalEstimate {
		t.Fatal(snapshot)
	}
	entries, err := service.usage.recentRequests(0)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries %v %v", entries, err)
	}
	for _, entry := range entries {
		if entry.Model != "gpt-4o-mini-2024-07-18" || entry.Cached != 40 || entry.RequestID == "" || entry.Amount == nil || *entry.Amount != 18000 {
			t.Fatal(entry)
		}
		var requested, raw string
		if err := service.usage.db.QueryRow(`SELECT requested_model,rates_nano_usd_per_token FROM request_ledger WHERE id=?`, entry.ID).Scan(&requested, &raw); err != nil || requested != "requested-alias" || !strings.Contains(raw, `"cached":75`) {
			t.Fatal(requested, raw, err)
		}
	}
	if err := service.usage.resetKeys(nil); err != nil {
		t.Fatal(err)
	}
	if mustUsage(t, service.usage).LocalEstimate != (localEstimate{}) {
		t.Fatal("reset kept estimate")
	}
	page, err := service.usage.recentRequests(entries[0].ID)
	if err != nil || len(page) != 1 || page[0].ID != entries[1].ID {
		t.Fatal(page, err)
	}
}

func TestLocalBillingReasonsAndRates(t *testing.T) {
	prices, err := loadPriceTable("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, model, tier, raw, reason string
		want                           int64
	}{
		{"image", "gpt-image-1", "", `{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"text_tokens":3,"image_tokens":7}}`, "priced", 165000},
		{"long context", "gpt-5.4", "default", `{"input_tokens":273000,"output_tokens":2}`, "priced", 1365045000},
		{"frozen codex rate", "gpt-5.2-codex-2026-01-01", "default", `{"input_tokens":100,"output_tokens":5,"input_tokens_details":{"cached_tokens":40}}`, "priced", 182000},
		{"standard tier", "gpt-6.2-sol", "standard", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":40}}`, "priced", 144000},
		{"cache write split", "gpt-5.6-sol", "default", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":30,"cache_write_tokens_details":{"ttl_30m_tokens":20,"ttl_12h_tokens":10}}}`, "priced", 480000},
		{"unknown cache duration", "gpt-5.6-sol", "default", `{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cache_write_tokens":20}}`, "usage_breakdown", 0},
		{"reported zero", "gpt-4o-mini", "", `{"input_tokens":0,"output_tokens":0}`, "priced", 0},
		{"unknown", "custom", "", `{"input_tokens":10,"output_tokens":1}`, "unknown_model", 0},
		{"missing", "gpt-4o-mini", "", `null`, "no_usage", 0},
		{"total only", "gpt-4o-mini", "", `{"total_tokens":12}`, "usage_breakdown", 0},
		{"unknown tier", "gpt-4o-mini", "flex", `{"input_tokens":10,"output_tokens":2}`, "unsupported_tier", 0},
		{"unknown modality", "gpt-image-1", "", `{"input_tokens":10,"output_tokens":2}`, "usage_breakdown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := usageCapture{billing: billingRequest{Model: tc.model, Tier: tc.tier, Status: 200}}
			capture.readUsage([]byte(tc.raw))
			quote := prices.estimateTokens(capture.billing, capture.usage)
			if quote.reason != tc.reason || (quote.amount != nil) != (tc.reason == "priced") || quote.amount != nil && *quote.amount != tc.want {
				t.Fatalf("quote %+v", quote)
			}
		})
	}
}

func TestDirectImageRequestUsesStandardInputRates(t *testing.T) {
	prices, err := loadPriceTable("")
	if err != nil {
		t.Fatal(err)
	}
	capture := usageCapture{billing: billingRequest{Model: "gpt-image-2", Status: 200, DirectImage: true}}
	capture.readUsage([]byte(`{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"text_tokens":4,"image_tokens":6,"cached_tokens":5}}`))
	quote := prices.estimateTokens(capture.billing, capture.usage)
	if quote.amount == nil || *quote.amount != 98000 || capture.billing.Details.Cached != 5 {
		t.Fatalf("unexpected estimate or modified raw usage: %+v", quote)
	}
}

func TestFailureOverridesReportedUsage(t *testing.T) {
	const usage = `"usage":{"input_tokens":2,"output_tokens":1}`
	for _, test := range []struct {
		name, body string
		status     int
		stream     bool
		want       int64
	}{
		{"upstream 500", `{` + usage + `}`, 500, false, 0},
		{"failed generation", `{"status":"failed",` + usage + `}`, 200, false, 0},
		{"failed event", "data: {" + usage + "}\n\ndata: {\"type\":\"response.failed\"}\n\n", 200, true, 0},
		{"chat stream error", "data: {" + usage + "}\n\ndata: {\"error\":{\"message\":\"failed\"}}\n\n", 200, true, 0},
		{"not a failure", `{"status":"incomplete","error":null,"output":[{"status":"failed"}],` + usage + `}`, 200, false, 900},
	} {
		t.Run(test.name, func(t *testing.T) {
			capture := usageCapture{stream: test.stream, billing: billingRequest{Model: "gpt-4o-mini", Status: test.status}}
			for _, value := range []byte(test.body) {
				capture.Write([]byte{value})
			}
			prices, err := loadPriceTable("")
			if err != nil {
				t.Fatal(err)
			}
			quote := prices.estimateTokens(capture.billing, capture.usage)
			if capture.usage.TotalTokens != 3 || quote.reason != "priced" || quote.amount == nil || *quote.amount != test.want {
				t.Fatal(capture.billing, quote)
			}
		})
	}
}

func TestBillingLogMatchesCommittedLedger(t *testing.T) {
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	var output bytes.Buffer
	service.logger = slog.New(slog.NewJSONHandler(&output, nil))
	for _, test := range []struct{ id, model, raw, reason string }{
		{"priced", "gpt-4o-mini", `{"prompt_tokens":12,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens":3}`, "priced"},
		{"zero", "gpt-4o-mini", `{"prompt_tokens":0,"completion_tokens":0}`, "priced"},
		{"unknown", "custom", `{"prompt_tokens":12,"completion_tokens":3}`, "unknown_model"},
	} {
		capture := usageCapture{billing: billingRequest{ID: test.id, Model: test.model, Status: 200, Tier: "default"}}
		capture.readUsage([]byte(test.raw))
		service.recordBilling(t.Context(), 1, &capture)
		var event struct {
			ledgerEntry
			Message string `json:"msg"`
		}
		decoder := json.NewDecoder(&output)
		if err := decoder.Decode(&event); err != nil || decoder.Decode(new(any)) != io.EOF {
			t.Fatalf("expected one log entry: %v", err)
		}
		entries, err := service.usage.recentRequests(0)
		if err != nil || len(entries) == 0 {
			t.Fatalf("ledger: %v, %v", entries, err)
		}
		entry := entries[0]
		if event.Message != "request billing recorded" || event.RequestID != entry.RequestID || event.KeyID != entry.KeyID || event.Model != entry.Model || event.Status != entry.Status {
			t.Fatalf("wrong request metadata: log %+v, ledger %+v", event, entry)
		}
		if event.tokenUsage != entry.tokenUsage || event.Cached != entry.Cached || event.Pricing != test.reason || event.Pricing != entry.Pricing {
			t.Fatalf("wrong usage or status: log %+v, ledger %+v", event, entry)
		}
		if (event.Amount == nil) != (entry.Amount == nil) || event.Amount != nil && *event.Amount != *entry.Amount {
			t.Fatalf("amount mismatch: log %+v, ledger %+v", event, entry)
		}
	}
	duplicate := usageCapture{billing: billingRequest{ID: "priced", Status: 200}}
	service.recordBilling(t.Context(), 1, &duplicate)
	if !strings.Contains(output.String(), `"msg":"record usage failed"`) || strings.Contains(output.String(), "request billing recorded") || mustUsage(t, service.usage).Total.Requests != 3 {
		t.Fatalf("duplicate transaction counted or logged as billed: %s", output.String())
	}
}

func TestMigrateOldLedgerAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old, err := sql.Open("sqlite", path+".usage.db")
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(`CREATE TABLE key_usage(key_id INTEGER PRIMARY KEY,period_start INTEGER NOT NULL,manual_reset INTEGER NOT NULL DEFAULT 0,requests INTEGER NOT NULL DEFAULT 0,prompt INTEGER NOT NULL DEFAULT 0,completion INTEGER NOT NULL DEFAULT 0,total INTEGER NOT NULL DEFAULT 0); INSERT INTO key_usage(key_id,period_start,requests,total) VALUES(1,?,5,50)`, usagePeriodStart(nowInBeijing(), 1).Unix())
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	tracker, err := newUsageTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.db.Close()
	if err := tracker.setResetDays([]config.KeyConfig{{ID: 1}}); err != nil {
		t.Fatal(err)
	}
	usage := tokenUsage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3}
	details := billingRequest{ID: "only-once", Model: "gpt-4o-mini", Status: 200, HasUsage: true, HasBreakdown: true}
	if _, err := tracker.record(1, usage, details); err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.record(1, usage, details); err == nil {
		t.Fatal("duplicate write succeeded")
	}
	snapshot := mustUsage(t, tracker)
	if snapshot.Total.Requests != 6 || snapshot.Total.TotalTokens != 53 || snapshot.LocalEstimate != (localEstimate{NanoUSD: 900, Priced: 1}) {
		t.Fatal(snapshot)
	}
}

func TestMigrateFailedRequestPrices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	open := func() *usageTracker {
		t.Helper()
		tracker, err := newUsageTracker(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := tracker.setResetDays([]config.KeyConfig{{ID: 1}, {ID: 2}}); err != nil {
			t.Fatal(err)
		}
		return tracker
	}
	tracker := open()
	record := func(keyID, status int, priced bool) {
		t.Helper()
		if _, err := tracker.record(keyID, tokenUsage{2, 1, 3}, billingRequest{Status: status, Model: "gpt-4o-mini", HasUsage: priced, HasBreakdown: priced}); err != nil {
			t.Fatal(err)
		}
	}
	for _, keyID := range []int{1, 2} {
		record(keyID, 400, false)
	}
	if err := tracker.resetKeys(nil); err != nil {
		t.Fatal(err)
	}
	for _, keyID := range []int{1, 2} {
		record(keyID, 502, false)
		record(keyID, 200, false)
		record(keyID, 200, true)
	}
	_, err := tracker.db.Exec(`UPDATE request_ledger SET estimated_nano_usd=NULL,pricing_status='upstream_error' WHERE http_status>=400;
		UPDATE key_usage SET priced_requests=1;
		UPDATE key_usage SET ledger_floor=NULL WHERE key_id=2;
		PRAGMA user_version=0`)
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		tracker = open()
		snapshot := mustUsage(t, tracker)
		for _, key := range []string{"1", "2"} {
			if snapshot.Keys[key].Requests != 3 || snapshot.EstimatesByKey[key] != (localEstimate{Priced: 2, NanoUSD: 900}) {
				t.Fatal(snapshot)
			}
		}
		entries, err := tracker.recentRequests(0)
		if err != nil || len(entries) != 8 {
			t.Fatal(entries, err)
		}
		for _, entry := range entries {
			if entry.Status >= 400 && (entry.Amount == nil || *entry.Amount != 0 || entry.Pricing != "priced") {
				t.Fatal(entry)
			}
			if entry.Pricing == "no_usage" && entry.Amount != nil {
				t.Fatal(entry)
			}
		}
		if err := tracker.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerAdminAPI(t *testing.T) {
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	if _, err := service.usage.record(1, tokenUsage{}, billingRequest{ID: "missing-usage", Status: 200}); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/admin/api/usage/requests"
	anonymous := httptest.NewRecorder()
	service.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, endpoint, nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatal(anonymous.Code)
	}
	login := httptest.NewRecorder()
	service.ServeHTTP(login, httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"api_key":"admin-secret"}`)))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	request.AddCookie(login.Result().Cookies()[0])
	writer := httptest.NewRecorder()
	service.ServeHTTP(writer, request)
	var body struct {
		Requests []ledgerEntry `json:"requests"`
	}
	if writer.Code != 200 || json.Unmarshal(writer.Body.Bytes(), &body) != nil || len(body.Requests) != 1 || body.Requests[0].Amount != nil || body.Requests[0].Pricing != "no_usage" {
		t.Fatal(writer.Body.String())
	}
}
