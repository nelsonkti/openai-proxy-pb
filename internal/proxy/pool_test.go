package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"openai-proxy/internal/config"
)

func TestIsQuotaExhaustedRestoresBody(t *testing.T) {
	response := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"insufficient_quota","message":"quota exhausted"}}`)),
	}
	if !IsQuotaExhausted(response) {
		t.Fatal("expected quota response")
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "insufficient_quota") {
		t.Fatalf("restored body = %q", body)
	}
}

func TestIsQuotaExhaustedDoesNotDisableRateLimit(t *testing.T) {
	response := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded"}}`)),
	}
	if IsQuotaExhausted(response) {
		t.Fatal("temporary rate limit must not be treated as exhausted quota")
	}
}

func TestMaskSecret(t *testing.T) {
	if got := MaskSecret("sk-1234567890"); got != "sk-1...7890" {
		t.Fatalf("masked secret = %q", got)
	}
}

func TestWeightedSelectionHonorsWeights(t *testing.T) {
	p := &Pool{
		selection: "weighted",
		entries: []*poolEntry{
			{key: config.KeyConfig{Weight: 1}},
			{key: config.KeyConfig{Weight: 3}},
		},
	}
	counts := make([]int, len(p.entries))
	for range 400 {
		selected := p.orderedActiveEntries()[0]
		for index, entry := range p.entries {
			if entry == selected {
				counts[index]++
			}
		}
	}
	if counts[0] != 100 || counts[1] != 300 {
		t.Fatalf("weighted counts = %v", counts)
	}
}

func TestModelRoutingFiltersBeforeWeightSelection(t *testing.T) {
	p := &Pool{
		selection: "weighted",
		entries: []*poolEntry{
			{id: 1, key: config.KeyConfig{ID: 1, Models: []string{"gpt-4o-image"}, Weight: 100}},
			{id: 2, key: config.KeyConfig{ID: 2, Models: []string{"gpt-4o"}, Weight: 1}},
			{id: 3, key: config.KeyConfig{ID: 3, Weight: 1}},
		},
	}
	for range 20 {
		entries, err := p.orderedActiveEntriesForModel("gpt-4o", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 || entries[0].id != 2 {
			t.Fatalf("model-specific key was not preferred: %+v", entries)
		}
	}
	if _, err := p.orderedActiveEntriesForModel("gpt-4o-mini", ""); err != nil {
		t.Fatalf("universal fallback should be available: %v", err)
	}
	p.entries[0].key.Models = []string{"text-*"}
	p.entries[1].key.Models = []string{"text-*"}
	p.entries[2].key.Models = []string{"text-*"}
	if _, err := p.orderedActiveEntriesForModel("gpt-4o-image", ""); err == nil {
		t.Fatal("expected no compatible key")
	}
}

func TestModelPatternMatchesPrefix(t *testing.T) {
	if !modelMatches("gpt-4o-*", "gpt-4o-mini") || modelMatches("gpt-4o", "gpt-4o-mini") {
		t.Fatal("unexpected model pattern matching")
	}
}
