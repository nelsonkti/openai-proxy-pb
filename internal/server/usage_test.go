package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"openai-proxy/internal/config"
)

func TestUsageLargeImage(t *testing.T) {
	image := `{"data":[{"b64_json":"` + strings.Repeat("a", 3<<20) + `"}],"usage":{"input_tokens":9,"output_tokens":510}}`
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		io.WriteString(writer, image)
	}))
	request := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"image"}`))
	request.Header.Set("Authorization", "Bearer client")
	recorder := httptest.NewRecorder()
	service.ServeHTTP(recorder, request)
	if recorder.Code != 200 || recorder.Body.String() != image {
		t.Fatal("image was not forwarded intact")
	}
	if got := mustUsage(t, service.usage).Total; got != (usageTotals{1, 9, 510, 519}) {
		t.Fatalf("large image usage: %+v", got)
	}
}

func TestUsageStreamOptions(t *testing.T) {
	service := newTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Options map[string]bool `json:"stream_options"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		switch request.URL.Path {
		case "/v1/chat/completions":
			if !payload.Options["other_option"] {
				t.Error("lost unrelated option")
			}
			if payload.Options["include_usage"] {
				io.WriteString(writer, "data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4}}\n\n")
			}
		case "/v1/responses":
			if payload.Options != nil {
				t.Error("stream_options injected on Responses")
			}
			io.WriteString(writer, "event: response.completed\r\ndata: {\"response\":{\"usage\":{\"input_tokens\":11,\"output_tokens\":2}}}\r\n\r\n")
		}
		io.WriteString(writer, "data: [DONE]\n\n")
	}))
	for _, tc := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"stream":true,"stream_options":{"other_option":true}}`},
		{"/v1/chat/completions", `{"stream":true,"stream_options":{"other_option":true,"include_usage":false}}`},
		{"/v1/responses", `{"stream":true}`},
	} {
		request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer client")
		recorder := httptest.NewRecorder()
		service.ServeHTTP(recorder, request)
		if recorder.Code != 200 {
			t.Fatal(recorder.Code)
		}
	}
	if got := mustUsage(t, service.usage).Total; got != (usageTotals{3, 14, 6, 20}) {
		t.Fatalf("SSE usage: %+v", got)
	}
}

func TestUsageCaptureFragments(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		stream     bool
		want       tokenUsage
	}{
		{"ignore generated text", `{"choices":[{"text":"\"usage\":{\"total_tokens\":900}"}],"nested":{"usage":{"total_tokens":999}}}`, false, tokenUsage{}},
		{"missing usage", "event: incomplete\r\ndata: {\"usage\":null}\r\n\r\n", true, tokenUsage{}},
		{"truncated usage", `{"usage":{"input_tokens":2`, false, tokenUsage{}},
		{"repeated cumulative usage", "data: {\"usage\":{\"total_tokens\":3}}\r\n\r\ndata: {\"usage\":{\r\ndata: \"total_tokens\":7}}\r\n\r\n", true, tokenUsage{TotalTokens: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := usageCapture{stream: tc.stream}
			for _, value := range []byte(tc.data) {
				capture.Write([]byte{value})
			}
			if capture.usage != tc.want {
				t.Fatalf("got %+v, want %+v", capture.usage, tc.want)
			}
		})
	}
}

func TestUsageConcurrentMigrationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	start := usagePeriodStart(nowInBeijing(), 5)
	legacy := fmt.Sprintf(`{"key_period_states":{"7":{"period_start":%q,"totals":{"requests":1,"total_tokens":9}}},"official_cost_usd":1.25}`, start.Format(time.RFC3339))
	if err := os.WriteFile(path+".usage.json", []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *usageTracker {
		tracker, err := newUsageTracker(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tracker.db.Close() })
		if err := tracker.setResetDays([]config.KeyConfig{{ID: 7, UsageResetDay: 5}, {ID: 8}}); err != nil {
			t.Fatal(err)
		}
		return tracker
	}
	first, second := open(), open()
	var workers sync.WaitGroup
	const count = 60
	for number := 0; number < count; number++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			tracker := []*usageTracker{first, second}[number%2]
			priced := billingRequest{ID: fmt.Sprintf("concurrent-%d", number), Model: "gpt-4o-mini", Status: 200, HasUsage: true, HasBreakdown: true}
			if _, err := tracker.record(7, tokenUsage{2, 3, 5}, priced); err != nil {
				t.Error(err)
			}
			if _, err := tracker.record(8, tokenUsage{1, 1, 2}, billingRequest{}); err != nil {
				t.Error(err)
			}
			snapshot, err := tracker.snapshot()
			if err != nil {
				t.Error(err)
				return
			}
			if snapshot.Total.TotalTokens != snapshot.Keys["7"].TotalTokens+snapshot.Keys["8"].TotalTokens {
				t.Error("inconsistent snapshot")
			}
		}()
	}
	workers.Wait()
	if err := first.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	snapshot := mustUsage(t, reopened)
	if snapshot.LocalEstimate != (localEstimate{NanoUSD: count * 2100, Priced: count}) {
		t.Fatalf("concurrent estimate after restart: %+v", snapshot.LocalEstimate)
	}
	if snapshot.Keys["7"] != (usageTotals{count + 1, count * 2, count * 3, count*5 + 9}) || snapshot.Keys["8"] != (usageTotals{count, count, count, count * 2}) || snapshot.OfficialCostUSD != 1.25 {
		t.Fatalf("reopened usage: %+v", snapshot)
	}
	if err := reopened.resetKeys([]int{7}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.db.Close(); err != nil {
		t.Fatal(err)
	}
	snapshot = mustUsage(t, open())
	if snapshot.Keys["7"] != (usageTotals{}) || snapshot.KeyPeriods["7"].ManualResetAt.IsZero() || snapshot.Total.TotalTokens != count*2 {
		t.Fatalf("reset not persisted: %+v", snapshot)
	}
}
