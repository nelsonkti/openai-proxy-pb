package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

func seedLedgerPage(t *testing.T, service *Server) {
	t.Helper()
	for number := 1; number <= 53; number++ {
		request := billingRequest{ID: fmt.Sprintf("page-%02d", number), Model: "gpt-4o-mini", Status: 200, HasUsage: number > 4, HasBreakdown: true}
		if number == 53 {
			request.Status, request.HasUsage = 400, false
		}
		if _, err := service.usage.record(1, tokenUsage{}, request); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerPageHTTP(t *testing.T) {
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	get := func(query string, authorized bool, want int) ledgerPage {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, server.URL+"/admin/api/usage/requests/page?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			request.Header.Set("X-Admin-Key", "admin-secret")
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("%s: got %d want %d", query, response.StatusCode, want)
		}
		var result ledgerPage
		if want == 200 {
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	get("", false, 401)
	for _, invalid := range []string{"page=0", "page_size=21", "pricing=invalid", "key_id=-1", "from_ms=30&until_ms=29", "snapshot=bad"} {
		get(invalid, true, 400)
	}
	if empty := get("", true, 200); empty.Page != 1 || empty.Total != 0 || empty.Requests == nil || empty.Snapshot != 0 {
		t.Fatal(empty)
	}
	seedLedgerPage(t, service)
	first := get("", true, 200)
	if first.Total != 53 || first.Priced != 49 || len(first.Requests) != 20 || first.Requests[0].ID != 53 {
		t.Fatal(first)
	}
	if _, err := service.usage.record(1, tokenUsage{}, billingRequest{ID: "new"}); err != nil {
		t.Fatal(err)
	}
	anchor := "snapshot=" + strconv.FormatInt(first.Snapshot, 10)
	middle := get(anchor+"&page=2", true, 200)
	last := get(anchor+"&page=3", true, 200)
	if middle.Total != 53 || len(middle.Requests) != 20 || middle.Requests[0].ID != 33 || last.Page != 3 || len(last.Requests) != 13 || last.Requests[0].ID != 13 {
		t.Fatal(middle, last)
	}
	if filtered := get(anchor+"&page=3&key_id=1&pricing=unpriced", true, 200); filtered.Page != 1 || filtered.Total != 4 || filtered.Priced != 0 {
		t.Fatal(filtered)
	}
	if exact := get(anchor+"&after_id=13&page=3", true, 200); exact.Page != 2 || exact.Total != 40 || len(exact.Requests) != 20 {
		t.Fatal(exact)
	}
	if one := get("request_id=page-53&pricing=priced", true, 200); one.Total != 1 || one.Requests[0].Amount == nil || *one.Requests[0].Amount != 0 {
		t.Fatal(one)
	}
	for _, empty := range []string{"key_id=2", "snapshot=0", "until_ms=1", "from_ms=9999999999999"} {
		if get(empty, true, 200).Total != 0 {
			t.Fatal(empty)
		}
	}
	for _, size := range []int{50, 100} {
		result := get(fmt.Sprintf("page_size=%d", size), true, 200)
		if result.Total != 54 || len(result.Requests) != min(54, size) {
			t.Fatal(result)
		}
	}
	if err := service.usage.resetKeys([]int{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.usage.record(1, tokenUsage{}, billingRequest{ID: "after-reset"}); err != nil {
		t.Fatal(err)
	}
	snapshot := mustUsage(t, service.usage)
	floor := snapshot.KeyPeriods["1"].LedgerFloor
	if floor == nil || *floor != 54 {
		t.Fatal(snapshot)
	}
	period := get(fmt.Sprintf("key_id=1&after_id=%d&snapshot=%d", *floor, snapshot.LedgerSnapshot), true, 200)
	if period.Total != 1 || period.Requests[0].RequestID != "after-reset" {
		t.Fatal(period)
	}
}

func TestRuntimeLogsBrowser(t *testing.T) {
	if os.Getenv("LOGS_BROWSER_TEST") != "1" {
		t.Skip("opt-in Playwright browser test")
	}
	service := newTestServerWithConfig(t, nil, configForAdminUsageSync())
	seedLedgerPage(t, service)
	for number := 0; number < 201; number++ {
		event := errorEvent{RequestID: fmt.Sprintf("page-%02d", number), Status: 500, Path: "/v1/test", Message: "test error"}
		if number == 53 {
			event.Status, event.Message = 400, "codex_byok_restricted_by_api_credit_promo: upstream message"
		}
		service.recordError(event)
	}
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	command := exec.CommandContext(t.Context(), "node", "testdata/logs_browser.cjs", server.URL)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("browser test: %v\n%s", err, output)
	}
}
