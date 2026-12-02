package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"openai-proxy/internal/config"
)

func TestPriceTableValidation(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"model":{"input":0.0009,"output":1}}`, `{"model":{"input":2,"outpt":3}}`, `{"model":{"input":-1,"output":1}}`, `{"model":{"input":0.5,"cached":1}}`, `{"model":{"input":1,"output":1}} {}`} {
		if err := (priceTable{}).overlay([]byte(raw)); (err == nil) != (raw == "{}") {
			t.Fatalf("overlay %q: %v", raw, err)
		}
	}
}

func TestManualPricesPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	setPrices := func(value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "model_prices.json"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	open := func() *usageTracker {
		t.Helper()
		tracker, err := newUsageTracker(configPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := tracker.setResetDays([]config.KeyConfig{{ID: 1}}); err != nil {
			t.Fatal(err)
		}
		return tracker
	}
	setPrices(`{"my-model":{"input":2,"cached":0.125,"output":4}}`)
	first := open()
	usage := tokenUsage{PromptTokens: 100, CompletionTokens: 3, TotalTokens: 103}
	request := billingRequest{Model: "my-model-2026-12-01", Status: 200, HasUsage: true, HasBreakdown: true, Details: usageDetails{Cached: 20}}
	const batch = 16
	var workers sync.WaitGroup
	for index := range batch {
		workers.Go(func() {
			record := request
			record.ID = fmt.Sprintf("first-%d", index)
			if _, err := first.record(1, usage, record); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	if err := first.db.Close(); err != nil {
		t.Fatal(err)
	}
	setPrices(`{"my-model":{"input":3,"cached":1,"output":5},"my-model-2026-12-01":{"input":4,"cached":2,"output":6}}`)
	second := open()
	defer second.db.Close()
	if _, err := second.record(1, usage, request); err != nil {
		t.Fatal(err)
	}
	const oldCost = 80*2000 + 20*125 + 3*4000
	const newCost = 80*4000 + 20*2000 + 3*6000
	snapshot := mustUsage(t, second)
	if snapshot.LocalEstimate != (localEstimate{NanoUSD: batch*oldCost + newCost, Priced: batch + 1}) || snapshot.EstimatesByKey["1"] != snapshot.LocalEstimate {
		t.Fatal(snapshot)
	}
	entries, err := second.recentRequests(0)
	if err != nil || len(entries) != batch+1 {
		t.Fatal(entries, err)
	}
	for index, entry := range entries {
		want := int64(oldCost)
		if index == 0 {
			want = newCost
		}
		if entry.Amount == nil || *entry.Amount != want {
			t.Fatal(entry)
		}
	}
	if _, _, ok := second.prices.publishedRates("gpt-4o-mini"); !ok {
		t.Fatal("override discarded a built-in price")
	}
}

func TestAdminShowsActivePriceTable(t *testing.T) {
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	writer := httptest.NewRecorder()
	service.writeAdminUsage(writer)
	var data struct {
		Prices priceTable `json:"model_rates_nano_usd_per_token"`
	}
	if err := json.Unmarshal(writer.Body.Bytes(), &data); err != nil || data.Prices["gpt-4o-mini"].Input != 150 {
		t.Fatal(data.Prices, err)
	}
}
