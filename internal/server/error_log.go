package server

import (
	"encoding/json"
	"strings"
)

const errorLogLimit = 200
const codexRestrictionCode = "codex_byok_restricted_by_api_credit_promo"

func upstreamErrorHint(message string) string {
	message = strings.TrimSpace(strings.TrimPrefix(message, "admin key test: "))
	code, _, _ := strings.Cut(message, ":")
	if strings.HasPrefix(message, "{") {
		var payload struct {
			Error   struct{ Code, Message string } `json:"error"`
			Message string                         `json:"message"`
		}
		if json.Unmarshal([]byte(message), &payload) != nil {
			return ""
		}
		code = payload.Error.Code
		message = payload.Error.Message
		if message == "" {
			message = payload.Message
		}
	}
	if code == codexRestrictionCode || strings.Contains(strings.ToLower(message), "this organization cannot be used for codex usage because it is enrolled in the monthly api credits benefit with chatgpt subscriptions") {
		return "当前密钥暂时无法用于 Codex 客户端。你可以换用支持 Codex Cli 或者CC GUI，或联系管理员获取帮助。"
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
