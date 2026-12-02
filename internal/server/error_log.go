package server

import "encoding/json"

const errorLogLimit = 200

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
		events = append(events, event)
	}
	return events, rows.Err()
}
