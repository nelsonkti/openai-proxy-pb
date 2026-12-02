package server

import (
	"encoding/json"
	"strings"
)

const errorLogLimit = 200

func upstreamErrorHint(message string) string {
	message = strings.TrimSpace(strings.TrimPrefix(message, "admin key test: "))
	code, _, _ := strings.Cut(message, ":")
	if strings.HasPrefix(message, "{") {
		var payload struct {
			Error struct{ Code string } `json:"error"`
		}
		if json.Unmarshal([]byte(message), &payload) != nil {
			return ""
		}
		code = payload.Error.Code
	}
	if code == "codex_byok_restricted_by_api_credit_promo" {
		return "当前组织已启用 ChatGPT 订阅的每月 API 赠送额度，无法使用 API Key 调用 Codex。请联系组织所有者，在 OpenAI 平台的「组织设置 → 账单概览」中取消该权益后再试。"
	}
	return ""
}

func (tracker *usageTracker) appendError(event errorEvent) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	tx, err := tracker.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO error_log(event) VALUES(?)`, string(data)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM error_log WHERE id < (SELECT id FROM error_log ORDER BY id DESC LIMIT 1 OFFSET ?)`, errorLogLimit-1); err != nil {
		return err
	}
	return tx.Commit()
}

func (tracker *usageTracker) listErrors() ([]errorEvent, error) {
	rows, err := tracker.db.Query(`SELECT event FROM error_log ORDER BY id DESC LIMIT ?`, errorLogLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]errorEvent, 0)
	for rows.Next() {
		var data []byte
		var event errorEvent
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return nil, err
		}
		event.Hint = upstreamErrorHint(event.Message)
		events = append(events, event)
	}
	return events, rows.Err()
}
