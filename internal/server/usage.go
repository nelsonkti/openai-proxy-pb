package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type usageTotals struct {
	Requests         int64 `json:"requests"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type usageSnapshot struct {
	Period               string                 `json:"period"`
	Total                usageTotals            `json:"total"`
	Keys                 map[string]usageTotals `json:"keys"`
	OfficialCostUSD      float64                `json:"official_cost_usd"`
	OfficialCostByKey    map[string]float64     `json:"official_cost_by_key,omitempty"`
	OfficialCostSyncedAt time.Time              `json:"official_cost_synced_at,omitempty"`
	OfficialCostError    string                 `json:"official_cost_error,omitempty"`
}

type usageTracker struct {
	mu                   sync.RWMutex
	path                 string
	period               string
	total                usageTotals
	keys                 map[int]usageTotals
	officialCostUSD      float64
	officialCostByKey    map[string]float64
	officialCostSyncedAt time.Time
	officialCostError    string
	lastSaved            time.Time
}

func newUsageTracker(configPath string) *usageTracker {
	tracker := &usageTracker{path: configPath + ".usage.json", period: usagePeriod(), keys: make(map[int]usageTotals), officialCostByKey: make(map[string]float64)}
	if strings.TrimSpace(configPath) == "" {
		tracker.path = ""
		return tracker
	}
	data, err := os.ReadFile(tracker.path)
	if err != nil {
		return tracker
	}
	var snapshot usageSnapshot
	if json.Unmarshal(data, &snapshot) != nil || snapshot.Period != tracker.period {
		return tracker
	}
	tracker.total = snapshot.Total
	tracker.officialCostUSD = snapshot.OfficialCostUSD
	tracker.officialCostByKey = snapshot.OfficialCostByKey
	if tracker.officialCostByKey == nil {
		tracker.officialCostByKey = make(map[string]float64)
	}
	tracker.officialCostSyncedAt = snapshot.OfficialCostSyncedAt
	tracker.officialCostError = snapshot.OfficialCostError
	for rawID, totals := range snapshot.Keys {
		var id int
		if _, err := fmt.Sscanf(rawID, "%d", &id); err == nil && id > 0 {
			tracker.keys[id] = totals
		}
	}
	return tracker
}

func usagePeriod() string { return usagePeriodAt(nowInBeijing()) }

func (t *usageTracker) ensurePeriodLocked() {
	period := usagePeriod()
	if t.period == period {
		return
	}
	t.period = period
	t.total = usageTotals{}
	t.keys = make(map[int]usageTotals)
	t.officialCostUSD = 0
	t.officialCostByKey = make(map[string]float64)
	t.officialCostSyncedAt = time.Time{}
	t.officialCostError = ""
	t.persistLocked()
}

func (t *usageTracker) recordRequest(keyID int) {
	if t == nil || keyID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	t.total.Requests++
	keyTotals := t.keys[keyID]
	keyTotals.Requests++
	t.keys[keyID] = keyTotals
	t.maybePersistLocked()
}

func (t *usageTracker) recordTokens(keyID int, prompt, completion, total int64) {
	if t == nil || keyID == 0 || (prompt == 0 && completion == 0 && total == 0) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	t.total.PromptTokens += prompt
	t.total.CompletionTokens += completion
	t.total.TotalTokens += total
	keyTotals := t.keys[keyID]
	keyTotals.PromptTokens += prompt
	keyTotals.CompletionTokens += completion
	keyTotals.TotalTokens += total
	t.keys[keyID] = keyTotals
	t.maybePersistLocked()
}

func (t *usageTracker) snapshot() usageSnapshot {
	if t == nil {
		return usageSnapshot{Period: usagePeriod(), Keys: map[string]usageTotals{}}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	keys := make(map[string]usageTotals, len(t.keys))
	for id, totals := range t.keys {
		keys[fmt.Sprintf("%d", id)] = totals
	}
	officialByKey := make(map[string]float64, len(t.officialCostByKey))
	for keyID, amount := range t.officialCostByKey {
		officialByKey[keyID] = amount
	}
	return usageSnapshot{Period: t.period, Total: t.total, Keys: keys, OfficialCostUSD: t.officialCostUSD, OfficialCostByKey: officialByKey, OfficialCostSyncedAt: t.officialCostSyncedAt, OfficialCostError: t.officialCostError}
}

func (t *usageTracker) reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.period = usagePeriod()
	t.total = usageTotals{}
	t.keys = make(map[int]usageTotals)
	t.officialCostUSD = 0
	t.officialCostByKey = make(map[string]float64)
	t.officialCostSyncedAt = time.Time{}
	t.officialCostError = ""
	t.persistLocked()
}

func (t *usageTracker) setOfficialCost(total float64, byKey map[string]float64, syncedAt time.Time, syncErr error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	if syncErr == nil {
		t.officialCostUSD = total
		t.officialCostByKey = byKey
		if t.officialCostByKey == nil {
			t.officialCostByKey = make(map[string]float64)
		}
		t.officialCostSyncedAt = syncedAt
		t.officialCostError = ""
	} else {
		t.officialCostError = syncErr.Error()
	}
	t.persistLocked()
}

func (t *usageTracker) maybePersistLocked() {
	if t.path != "" && time.Since(t.lastSaved) >= 5*time.Second {
		t.persistLocked()
	}
}

func (t *usageTracker) persistLocked() {
	if t.path == "" {
		return
	}
	keys := make(map[string]usageTotals, len(t.keys))
	for id, totals := range t.keys {
		keys[fmt.Sprintf("%d", id)] = totals
	}
	data, err := json.MarshalIndent(usageSnapshot{Period: t.period, Total: t.total, Keys: keys, OfficialCostUSD: t.officialCostUSD, OfficialCostByKey: t.officialCostByKey, OfficialCostSyncedAt: t.officialCostSyncedAt, OfficialCostError: t.officialCostError}, "", "  ")
	if err != nil {
		return
	}
	temporary, err := os.CreateTemp(filepath.Dir(t.path), ".openai-proxy-usage-*")
	if err != nil {
		return
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Close(); err != nil {
		return
	}
	if err := os.Rename(temporaryName, t.path); err == nil {
		t.lastSaved = time.Now()
	}
}

type tokenUsage struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}

func parseTokenUsage(data []byte) (tokenUsage, bool) {
	var payload struct {
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
			InputTokens      int64 `json:"input_tokens"`
			OutputTokens     int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &payload) == nil {
		usage := tokenUsage{PromptTokens: payload.Usage.PromptTokens, CompletionTokens: payload.Usage.CompletionTokens, TotalTokens: payload.Usage.TotalTokens}
		if usage.PromptTokens == 0 {
			usage.PromptTokens = payload.Usage.InputTokens
		}
		if usage.CompletionTokens == 0 {
			usage.CompletionTokens = payload.Usage.OutputTokens
		}
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		if usage.TotalTokens > 0 || usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
			return usage, true
		}
	}
	if !strings.Contains(string(data), "data:") && !strings.Contains(string(data), "\n") {
		return tokenUsage{}, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
		if line == "" || line == "[DONE]" {
			continue
		}
		if usage, ok := parseTokenUsage([]byte(line)); ok {
			return usage, true
		}
	}
	return tokenUsage{}, false
}

type usageTrackingBody struct {
	io.ReadCloser
	keyID   int
	tracker *usageTracker
	buffer  []byte
	done    bool
}

func (b *usageTrackingBody) Read(data []byte) (int, error) {
	count, err := b.ReadCloser.Read(data)
	if count > 0 && len(b.buffer) < 2<<20 {
		remaining := (2 << 20) - len(b.buffer)
		if count < remaining {
			remaining = count
		}
		b.buffer = append(b.buffer, data[:remaining]...)
	}
	if err != nil {
		b.finish()
	}
	return count, err
}

func (b *usageTrackingBody) Close() error {
	err := b.ReadCloser.Close()
	b.finish()
	return err
}

func (b *usageTrackingBody) finish() {
	if b.done {
		return
	}
	b.done = true
	if usage, ok := parseTokenUsage(b.buffer); ok {
		b.tracker.recordTokens(b.keyID, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens)
	}
}
