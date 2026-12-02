package server

import (
	"database/sql"
	"encoding/json"
	"time"
)

type localEstimate struct {
	NanoUSD int64 `json:"nano_usd"`
	Priced  int64 `json:"priced_requests"`
}

func initRequestLedger(tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('key_usage') WHERE name='estimated_nano_usd')`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(`ALTER TABLE key_usage ADD COLUMN estimated_nano_usd INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE key_usage ADD COLUMN priced_requests INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('key_usage') WHERE name='ledger_floor')`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(`ALTER TABLE key_usage ADD COLUMN ledger_floor INTEGER`); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_ledger (
		id INTEGER PRIMARY KEY, request_id TEXT NOT NULL, key_id INTEGER NOT NULL, completed_at INTEGER NOT NULL,
		requested_model TEXT NOT NULL, model TEXT NOT NULL, service_tier TEXT NOT NULL, http_status INTEGER NOT NULL,
		prompt INTEGER NOT NULL, completion INTEGER NOT NULL, total INTEGER NOT NULL, input_details TEXT NOT NULL,
		rates_nano_usd_per_token TEXT, estimated_nano_usd INTEGER, pricing_status TEXT NOT NULL);
		CREATE UNIQUE INDEX IF NOT EXISTS request_ledger_request_id ON request_ledger(request_id) WHERE request_id<>'';
		CREATE INDEX IF NOT EXISTS request_ledger_time ON request_ledger(completed_at);
		CREATE INDEX IF NOT EXISTS request_ledger_key_time ON request_ledger(key_id,completed_at)`)
	if err != nil {
		return err
	}
	return migrateFailedRequestPrices(tx)
}

func migrateFailedRequestPrices(tx *sql.Tx) error {
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version >= 1 {
		return err
	}
	const failed = `pricing_status='upstream_error' AND estimated_nano_usd IS NULL AND http_status>0 AND http_status NOT BETWEEN 200 AND 299`
	_, err := tx.Exec(`WITH period_rows AS (
		SELECT ledger.key_id, ledger.http_status, ledger.pricing_status, ledger.estimated_nano_usd, usage.requests,
			ROW_NUMBER() OVER (PARTITION BY ledger.key_id ORDER BY ledger.id DESC) AS newest
		FROM request_ledger AS ledger JOIN key_usage AS usage USING(key_id)
		WHERE usage.requests>0 AND ledger.id>COALESCE(usage.ledger_floor,0)
	), corrections AS (
		SELECT key_id,COUNT(*) AS count FROM period_rows WHERE newest<=requests AND ` + failed + ` GROUP BY key_id
	) UPDATE key_usage SET priced_requests=priced_requests+corrections.count FROM corrections WHERE key_usage.key_id=corrections.key_id;
	UPDATE request_ledger SET estimated_nano_usd=0,pricing_status='priced' WHERE ` + failed + `;
	PRAGMA user_version=1`)
	return err
}

func insertRequest(tx *sql.Tx, now time.Time, keyID int, usage tokenUsage, request billingRequest, quote priceQuote) error {
	details, err := json.Marshal(request.Details)
	if err != nil {
		return err
	}
	var rates *string
	if quote.rates != nil {
		data, err := json.Marshal(quote.rates)
		if err != nil {
			return err
		}
		text := string(data)
		rates = &text
	}
	_, err = tx.Exec(`INSERT INTO request_ledger(request_id,key_id,completed_at,requested_model,model,service_tier,http_status,prompt,completion,total,input_details,rates_nano_usd_per_token,estimated_nano_usd,pricing_status) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, request.ID, keyID, now.UnixMilli(), request.RequestedModel, request.Model, request.Tier, request.Status, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, string(details), rates, quote.amount, quote.reason)
	return err
}

type ledgerEntry struct {
	ID          int64  `json:"id"`
	RequestID   string `json:"request_id"`
	CompletedAt int64  `json:"completed_at_ms"`
	KeyID       int    `json:"key_id"`
	Model       string `json:"model"`
	Status      int    `json:"http_status"`
	tokenUsage
	Cached  int64  `json:"cached_tokens"`
	Amount  *int64 `json:"estimated_nano_usd"`
	Pricing string `json:"pricing_status"`
}

const ledgerSelect = `SELECT id,request_id,completed_at,key_id,model,http_status,prompt,completion,total,json_extract(input_details,'$.cached_tokens'),estimated_nano_usd,pricing_status FROM request_ledger`

func (tracker *usageTracker) recentRequests(before int64) ([]ledgerEntry, error) {
	query := ledgerSelect
	var args []any
	if before > 0 {
		query += ` WHERE id<?`
		args = append(args, before)
	}
	return readLedgerRows(tracker.db.Query(query+` ORDER BY id DESC LIMIT 50`, args...))
}

func readLedgerRows(rows *sql.Rows, err error) ([]ledgerEntry, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]ledgerEntry, 0)
	for rows.Next() {
		var entry ledgerEntry
		if err := rows.Scan(&entry.ID, &entry.RequestID, &entry.CompletedAt, &entry.KeyID, &entry.Model, &entry.Status, &entry.PromptTokens, &entry.CompletionTokens, &entry.TotalTokens, &entry.Cached, &entry.Amount, &entry.Pricing); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
