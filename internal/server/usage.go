package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	_ "modernc.org/sqlite"
	"openai-proxy/internal/config"
)

type usageTotals struct {
	Requests         int64 `json:"requests"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type usagePeriodInfo struct {
	LedgerFloor   *int64    `json:"ledger_floor,omitempty"`
	ResetDay      int       `json:"reset_day"`
	PeriodStart   time.Time `json:"period_start"`
	NextResetAt   time.Time `json:"next_reset_at"`
	ManualResetAt time.Time `json:"manual_reset_at,omitempty"`
}

type officialUsageCost struct {
	OfficialCostUSD      float64            `json:"official_cost_usd"`
	OfficialCostByKey    map[string]float64 `json:"official_cost_by_key,omitempty"`
	OfficialCostSyncedAt time.Time          `json:"official_cost_synced_at,omitzero"`
	OfficialCostError    string             `json:"official_cost_error,omitempty"`
}

type usageSnapshot struct {
	LedgerSnapshot int64                      `json:"ledger_snapshot"`
	LocalEstimate  localEstimate              `json:"local_estimate"`
	EstimatesByKey map[string]localEstimate   `json:"estimates_by_key,omitempty"`
	Period         string                     `json:"period"`
	Total          usageTotals                `json:"total"`
	Keys           map[string]usageTotals     `json:"keys"`
	KeyPeriods     map[string]usagePeriodInfo `json:"key_periods,omitempty"`
	officialUsageCost
}

type usageTracker struct {
	db        *sql.DB
	prices    priceTable
	mu        sync.RWMutex
	resetDays map[int]int
}

func newUsageTracker(configPath string) (*usageTracker, error) {
	prices, err := loadPriceTable(configPath)
	if err != nil {
		return nil, err
	}
	path := ":memory:"
	if configPath != "" {
		path = configPath + ".usage.db"
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	tracker := &usageTracker{db: db, prices: prices}
	if err := tracker.initialize(configPath); err != nil {
		db.Close()
		return nil, err
	}
	return tracker, nil
}

func (tracker *usageTracker) initialize(configPath string) error {
	if _, err := tracker.db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL;`); err != nil {
		return err
	}
	tx, err := tracker.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS key_usage (
		key_id INTEGER PRIMARY KEY, period_start INTEGER NOT NULL, manual_reset INTEGER NOT NULL DEFAULT 0,
		requests INTEGER NOT NULL DEFAULT 0, prompt INTEGER NOT NULL DEFAULT 0,
		completion INTEGER NOT NULL DEFAULT 0, total INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE IF NOT EXISTS official_cost (id INTEGER PRIMARY KEY CHECK(id=1), data TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS error_log (id INTEGER PRIMARY KEY, event TEXT NOT NULL);`); err != nil {
		return err
	}
	var initialized int
	if err := initRequestLedger(tx); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT count(*) FROM official_cost`).Scan(&initialized); err != nil {
		return err
	}
	if initialized == 0 {
		var cost officialUsageCost
		if configPath != "" {
			cost, err = importLegacyUsage(tx, configPath+".usage.json")
			if err != nil {
				return fmt.Errorf("import legacy usage: %w", err)
			}
		}
		if err := writeOfficialCost(tx, cost); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func importLegacyUsage(tx *sql.Tx, path string) (officialUsageCost, error) {
	var legacy struct {
		usageSnapshot
		States map[string]struct {
			PeriodStart   time.Time   `json:"period_start"`
			ManualResetAt time.Time   `json:"manual_reset_at"`
			Totals        usageTotals `json:"totals"`
		} `json:"key_period_states"`
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return officialUsageCost{}, nil
	}
	if err != nil {
		return officialUsageCost{}, err
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return officialUsageCost{}, err
	}
	insert := func(rawID string, start, reset time.Time, totals usageTotals) error {
		id, err := strconv.Atoi(rawID)
		if err != nil || id <= 0 {
			return fmt.Errorf("invalid legacy key ID %q", rawID)
		}
		var manual int64
		if !reset.IsZero() {
			manual = reset.UnixNano()
		}
		_, err = tx.Exec(`INSERT INTO key_usage (key_id,period_start,manual_reset,requests,prompt,completion,total) VALUES(?,?,?,?,?,?,?)`, id, start.Unix(), manual, totals.Requests, totals.PromptTokens, totals.CompletionTokens, totals.TotalTokens)
		return err
	}
	if len(legacy.States) > 0 {
		for id, state := range legacy.States {
			if err := insert(id, state.PeriodStart, state.ManualResetAt, state.Totals); err != nil {
				return officialUsageCost{}, err
			}
		}
	} else if len(legacy.Keys) > 0 {
		start, err := time.ParseInLocation("2006-01", legacy.Period, beijingLocation)
		if err != nil {
			return officialUsageCost{}, err
		}
		for id, totals := range legacy.Keys {
			if err := insert(id, start, time.Time{}, totals); err != nil {
				return officialUsageCost{}, err
			}
		}
	}
	return legacy.officialUsageCost, nil
}

func ensureKeyPeriod(tx *sql.Tx, id int, start time.Time) error {
	_, err := tx.Exec(`INSERT INTO key_usage(key_id,period_start,ledger_floor) VALUES(?,?,(SELECT COALESCE(MAX(id),0) FROM request_ledger)) ON CONFLICT(key_id) DO UPDATE SET
		period_start=excluded.period_start, ledger_floor=excluded.ledger_floor, manual_reset=0, requests=0, prompt=0, completion=0, total=0, estimated_nano_usd=0, priced_requests=0
		WHERE period_start<>excluded.period_start`, id, start.Unix())
	return err
}

func (tracker *usageTracker) setResetDays(keys []config.KeyConfig) error {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tx, err := tracker.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	days := make(map[int]int, len(keys))
	now := nowInBeijing()
	for _, key := range keys {
		days[key.ID] = usageResetDay(key.UsageResetDay)
		if err := ensureKeyPeriod(tx, key.ID, usagePeriodStart(now, days[key.ID])); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tracker.resetDays = days
	return nil
}

func (tracker *usageTracker) record(keyID int, usage tokenUsage, request billingRequest) (priceQuote, error) {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	tx, err := tracker.db.Begin()
	if err != nil {
		return priceQuote{}, err
	}
	defer tx.Rollback()
	now := nowInBeijing()
	if err := ensureKeyPeriod(tx, keyID, usagePeriodStart(now, tracker.resetDays[keyID])); err != nil {
		return priceQuote{}, err
	}
	quote := tracker.prices.estimateTokens(request, usage)
	if err := insertRequest(tx, now, keyID, usage, request, quote); err != nil {
		return priceQuote{}, err
	}
	if _, err := tx.Exec(`UPDATE key_usage SET requests=requests+1,prompt=prompt+?,completion=completion+?,total=total+?,estimated_nano_usd=estimated_nano_usd+COALESCE(?,0),priced_requests=priced_requests+? WHERE key_id=?`, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, quote.amount, quote.amount != nil, keyID); err != nil {
		return priceQuote{}, err
	}
	if err := tx.Commit(); err != nil {
		return priceQuote{}, err
	}
	return quote, nil
}

func (tracker *usageTracker) snapshot() (usageSnapshot, error) {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	tx, err := tracker.db.Begin()
	if err != nil {
		return usageSnapshot{}, err
	}
	defer tx.Rollback()
	now := nowInBeijing()
	result := usageSnapshot{Period: usagePeriodAt(now), Keys: make(map[string]usageTotals), KeyPeriods: make(map[string]usagePeriodInfo)}
	result.officialUsageCost, err = readOfficialCost(tx)
	if err != nil {
		return usageSnapshot{}, err
	}
	result.EstimatesByKey = make(map[string]localEstimate)
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM request_ledger`).Scan(&result.LedgerSnapshot); err != nil {
		return usageSnapshot{}, err
	}
	rows, err := tx.Query(`SELECT key_id,period_start,manual_reset,requests,prompt,completion,total,estimated_nano_usd,priced_requests,ledger_floor FROM key_usage`)
	if err != nil {
		return usageSnapshot{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var start, manual int64
		var totals usageTotals
		var estimate localEstimate
		var floor *int64
		if err := rows.Scan(&id, &start, &manual, &totals.Requests, &totals.PromptTokens, &totals.CompletionTokens, &totals.TotalTokens, &estimate.NanoUSD, &estimate.Priced, &floor); err != nil {
			return usageSnapshot{}, err
		}
		day, configured := tracker.resetDays[id]
		if !configured {
			continue
		}
		period := usagePeriodInfo{ResetDay: day, PeriodStart: usagePeriodStart(now, day), NextResetAt: nextUsageResetAt(now, day)}
		key := strconv.Itoa(id)
		if start == period.PeriodStart.Unix() {
			period.LedgerFloor = floor
			result.EstimatesByKey[key] = estimate
			result.LocalEstimate.NanoUSD += estimate.NanoUSD
			result.LocalEstimate.Priced += estimate.Priced
			if manual != 0 {
				period.ManualResetAt = time.Unix(0, manual).In(beijingLocation)
			}
			if totals != (usageTotals{}) {
				result.Keys[key] = totals
			}
			result.Total.Requests += totals.Requests
			result.Total.PromptTokens += totals.PromptTokens
			result.Total.CompletionTokens += totals.CompletionTokens
			result.Total.TotalTokens += totals.TotalTokens
		}
		result.KeyPeriods[key] = period
	}
	return result, rows.Err()
}

func (tracker *usageTracker) resetKeys(ids []int) error {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	tx, err := tracker.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ids == nil {
		for id := range tracker.resetDays {
			ids = append(ids, id)
		}
	}
	now := nowInBeijing()
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE key_usage SET period_start=?,manual_reset=?,ledger_floor=(SELECT COALESCE(MAX(id),0) FROM request_ledger),requests=0,prompt=0,completion=0,total=0,estimated_nano_usd=0,priced_requests=0 WHERE key_id=?`, usagePeriodStart(now, tracker.resetDays[id]).Unix(), now.UnixNano(), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func readOfficialCost(tx *sql.Tx) (officialUsageCost, error) {
	var cost officialUsageCost
	var data []byte
	if err := tx.QueryRow(`SELECT data FROM official_cost WHERE id=1`).Scan(&data); err != nil {
		return cost, err
	}
	err := json.Unmarshal(data, &cost)
	return cost, err
}

func writeOfficialCost(tx *sql.Tx, cost officialUsageCost) error {
	data, err := json.Marshal(cost)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO official_cost(id,data) VALUES(1,?)`, string(data))
	return err
}

func (tracker *usageTracker) setOfficialCost(total float64, byKey map[string]float64, syncedAt time.Time, syncErr error) error {
	tx, err := tracker.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cost := officialUsageCost{OfficialCostUSD: total, OfficialCostByKey: byKey, OfficialCostSyncedAt: syncedAt}
	if syncErr != nil {
		cost, err = readOfficialCost(tx)
		if err != nil {
			return err
		}
		cost.OfficialCostError = syncErr.Error()
	}
	if err := writeOfficialCost(tx, cost); err != nil {
		return err
	}
	return tx.Commit()
}
