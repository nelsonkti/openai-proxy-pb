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

	"openai-proxy/internal/config"
)

type usageTotals struct {
	Requests         int64 `json:"requests"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type usagePeriodInfo struct {
	ResetDay      int       `json:"reset_day"`
	PeriodStart   time.Time `json:"period_start"`
	NextResetAt   time.Time `json:"next_reset_at"`
	ManualResetAt time.Time `json:"manual_reset_at,omitempty"`
}

type usageKeyState struct {
	PeriodStart   time.Time
	Totals        usageTotals
	ManualResetAt time.Time
}

type persistedUsageKeyState struct {
	PeriodStart   time.Time   `json:"period_start"`
	Totals        usageTotals `json:"totals"`
	ManualResetAt time.Time   `json:"manual_reset_at,omitempty"`
}

type usageSnapshot struct {
	Period               string                     `json:"period"`
	Total                usageTotals                `json:"total"`
	Keys                 map[string]usageTotals     `json:"keys"`
	KeyPeriods           map[string]usagePeriodInfo `json:"key_periods,omitempty"`
	OfficialCostUSD      float64                    `json:"official_cost_usd"`
	OfficialCostByKey    map[string]float64         `json:"official_cost_by_key,omitempty"`
	OfficialCostSyncedAt time.Time                  `json:"official_cost_synced_at,omitempty"`
	OfficialCostError    string                     `json:"official_cost_error,omitempty"`
}

type usageTracker struct {
	mu                   sync.RWMutex
	path                 string
	period               string
	total                usageTotals
	keys                 map[int]usageKeyState
	resetDays            map[int]int
	configuredKeys       map[int]struct{}
	officialCostUSD      float64
	officialCostByKey    map[string]float64
	officialCostSyncedAt time.Time
	officialCostError    string
	lastSaved            time.Time
}

func newUsageTracker(configPath string) *usageTracker {
	tracker := &usageTracker{path: configPath + ".usage.json", period: usagePeriod(), keys: make(map[int]usageKeyState), resetDays: make(map[int]int), configuredKeys: make(map[int]struct{}), officialCostByKey: make(map[string]float64)}
	if strings.TrimSpace(configPath) == "" {
		tracker.path = ""
		return tracker
	}
	data, err := os.ReadFile(tracker.path)
	if err != nil {
		return tracker
	}
	var snapshot struct {
		Period               string                            `json:"period"`
		Total                usageTotals                       `json:"total"`
		Keys                 map[string]usageTotals            `json:"keys"`
		KeyPeriods           map[string]persistedUsageKeyState `json:"key_period_states"`
		OfficialCostUSD      float64                           `json:"official_cost_usd"`
		OfficialCostByKey    map[string]float64                `json:"official_cost_by_key"`
		OfficialCostSyncedAt time.Time                         `json:"official_cost_synced_at"`
		OfficialCostError    string                            `json:"official_cost_error"`
	}
	if json.Unmarshal(data, &snapshot) != nil {
		return tracker
	}
	tracker.period = snapshot.Period
	if tracker.period == "" {
		tracker.period = usagePeriod()
	}
	tracker.total = snapshot.Total
	tracker.officialCostUSD = snapshot.OfficialCostUSD
	tracker.officialCostByKey = snapshot.OfficialCostByKey
	if tracker.officialCostByKey == nil {
		tracker.officialCostByKey = make(map[string]float64)
	}
	tracker.officialCostSyncedAt = snapshot.OfficialCostSyncedAt
	tracker.officialCostError = snapshot.OfficialCostError
	for rawID, state := range snapshot.KeyPeriods {
		var id int
		if _, err := fmt.Sscanf(rawID, "%d", &id); err == nil && id > 0 {
			tracker.keys[id] = usageKeyState{PeriodStart: state.PeriodStart, Totals: state.Totals, ManualResetAt: state.ManualResetAt}
		}
	}
	// Migrate the previous natural-month file format into the new per-key format.
	if len(tracker.keys) == 0 {
		for rawID, totals := range snapshot.Keys {
			var id int
			if _, err := fmt.Sscanf(rawID, "%d", &id); err == nil && id > 0 {
				tracker.keys[id] = usageKeyState{PeriodStart: usagePeriodStart(nowInBeijing(), 1), Totals: totals}
			}
		}
	}
	return tracker
}

func usagePeriod() string { return usagePeriodAt(nowInBeijing()) }

func (t *usageTracker) setResetDays(keys []config.KeyConfig) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.configuredKeys = make(map[int]struct{}, len(keys))
	for _, key := range keys {
		if key.ID > 0 {
			id := key.ID
			t.configuredKeys[id] = struct{}{}
			t.resetDays[id] = usageResetDay(key.UsageResetDay)
			if _, exists := t.keys[id]; !exists {
				t.keys[id] = usageKeyState{PeriodStart: usagePeriodStart(nowInBeijing(), t.resetDays[id])}
			}
		}
	}
	t.ensurePeriodsLocked()
}

func (t *usageTracker) resetDayLocked(keyID int) int {
	if day, ok := t.resetDays[keyID]; ok {
		return usageResetDay(day)
	}
	return 1
}

func (t *usageTracker) ensurePeriodsLocked() {
	now := nowInBeijing()
	for id, state := range t.keys {
		start := usagePeriodStart(now, t.resetDayLocked(id))
		if state.PeriodStart.IsZero() || !state.PeriodStart.Equal(start) {
			state.PeriodStart = start
			state.Totals = usageTotals{}
			state.ManualResetAt = time.Time{}
			t.keys[id] = state
		}
	}
	t.period = usagePeriod()
	t.recalculateTotalLocked()
}

func (t *usageTracker) recalculateTotalLocked() {
	t.total = usageTotals{}
	for id, state := range t.keys {
		if len(t.configuredKeys) > 0 {
			if _, ok := t.configuredKeys[id]; !ok {
				continue
			}
		}
		t.total.Requests += state.Totals.Requests
		t.total.PromptTokens += state.Totals.PromptTokens
		t.total.CompletionTokens += state.Totals.CompletionTokens
		t.total.TotalTokens += state.Totals.TotalTokens
	}
}

func (t *usageTracker) ensurePeriodLocked() {
	t.ensurePeriodsLocked()
}

func (t *usageTracker) recordRequest(keyID int) {
	if t == nil || keyID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	state := t.keys[keyID]
	if state.PeriodStart.IsZero() {
		state.PeriodStart = usagePeriodStart(nowInBeijing(), t.resetDayLocked(keyID))
	}
	state.Totals.Requests++
	t.keys[keyID] = state
	t.recalculateTotalLocked()
	t.maybePersistLocked()
}

func (t *usageTracker) recordTokens(keyID int, prompt, completion, total int64) {
	if t == nil || keyID == 0 || (prompt == 0 && completion == 0 && total == 0) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	state := t.keys[keyID]
	if state.PeriodStart.IsZero() {
		state.PeriodStart = usagePeriodStart(nowInBeijing(), t.resetDayLocked(keyID))
	}
	state.Totals.PromptTokens += prompt
	state.Totals.CompletionTokens += completion
	state.Totals.TotalTokens += total
	t.keys[keyID] = state
	t.recalculateTotalLocked()
	t.maybePersistLocked()
}

func (t *usageTracker) snapshot() usageSnapshot {
	if t == nil {
		return usageSnapshot{Period: usagePeriod(), Keys: map[string]usageTotals{}, KeyPeriods: map[string]usagePeriodInfo{}}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensurePeriodLocked()
	keys := make(map[string]usageTotals, len(t.keys))
	periods := make(map[string]usagePeriodInfo, len(t.keys))
	now := nowInBeijing()
	for id, state := range t.keys {
		rawID := fmt.Sprintf("%d", id)
		if state.Totals != (usageTotals{}) {
			keys[rawID] = state.Totals
		}
		day := t.resetDayLocked(id)
		periods[rawID] = usagePeriodInfo{ResetDay: day, PeriodStart: state.PeriodStart, NextResetAt: nextUsageResetAt(now, day), ManualResetAt: state.ManualResetAt}
	}
	officialByKey := make(map[string]float64, len(t.officialCostByKey))
	for keyID, amount := range t.officialCostByKey {
		officialByKey[keyID] = amount
	}
	return usageSnapshot{Period: t.period, Total: t.total, Keys: keys, KeyPeriods: periods, OfficialCostUSD: t.officialCostUSD, OfficialCostByKey: officialByKey, OfficialCostSyncedAt: t.officialCostSyncedAt, OfficialCostError: t.officialCostError}
}

func (t *usageTracker) resetKey(keyID int) bool {
	if t == nil || keyID <= 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.keys[keyID]; !exists {
		t.keys[keyID] = usageKeyState{}
	}
	state := t.keys[keyID]
	state.PeriodStart = usagePeriodStart(nowInBeijing(), t.resetDayLocked(keyID))
	state.Totals = usageTotals{}
	state.ManualResetAt = nowInBeijing()
	t.keys[keyID] = state
	t.recalculateTotalLocked()
	t.persistLocked()
	return true
}

func (t *usageTracker) resetKeys(keyIDs []int) {
	if t == nil {
		return
	}
	if len(keyIDs) == 0 {
		t.mu.Lock()
		defer t.mu.Unlock()
		now := nowInBeijing()
		for id, state := range t.keys {
			state.PeriodStart = usagePeriodStart(now, t.resetDayLocked(id))
			state.Totals = usageTotals{}
			state.ManualResetAt = now
			t.keys[id] = state
		}
		t.recalculateTotalLocked()
		t.persistLocked()
		return
	}
	for _, id := range keyIDs {
		t.resetKey(id)
	}
}

func (t *usageTracker) reset() { t.resetKeys(nil) }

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
	states := make(map[string]persistedUsageKeyState, len(t.keys))
	for id, state := range t.keys {
		rawID := fmt.Sprintf("%d", id)
		keys[rawID] = state.Totals
		states[rawID] = persistedUsageKeyState{PeriodStart: state.PeriodStart, Totals: state.Totals, ManualResetAt: state.ManualResetAt}
	}
	data, err := json.MarshalIndent(struct {
		Period               string                            `json:"period"`
		Total                usageTotals                       `json:"total"`
		Keys                 map[string]usageTotals            `json:"keys"`
		KeyPeriods           map[string]persistedUsageKeyState `json:"key_period_states"`
		OfficialCostUSD      float64                           `json:"official_cost_usd"`
		OfficialCostByKey    map[string]float64                `json:"official_cost_by_key,omitempty"`
		OfficialCostSyncedAt time.Time                         `json:"official_cost_synced_at,omitempty"`
		OfficialCostError    string                            `json:"official_cost_error,omitempty"`
	}{t.period, t.total, keys, states, t.officialCostUSD, t.officialCostByKey, t.officialCostSyncedAt, t.officialCostError}, "", "  ")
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
