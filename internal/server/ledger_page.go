package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type ledgerQuery struct {
	Page, Size, Snapshot, After, From, Until, Key int64
	Pricing, RequestID                            string
}

func parseLedgerQuery(values url.Values) (ledgerQuery, error) {
	query := ledgerQuery{Page: 1, Size: 20, Snapshot: -1, Pricing: values.Get("pricing"), RequestID: strings.TrimSpace(values.Get("request_id"))}
	for name, dest := range map[string]*int64{"page": &query.Page, "page_size": &query.Size, "snapshot": &query.Snapshot, "after_id": &query.After, "from_ms": &query.From, "until_ms": &query.Until, "key_id": &query.Key} {
		if values.Has(name) {
			number, err := strconv.ParseInt(values.Get(name), 10, 64)
			if err != nil || number < 0 || (name == "page" || name == "key_id" || name == "until_ms") && number == 0 {
				return query, fmt.Errorf("invalid %s", name)
			}
			*dest = number
		}
	}
	if query.Size != 20 && query.Size != 50 && query.Size != 100 {
		return query, fmt.Errorf("invalid page_size")
	}
	if query.Pricing != "" && query.Pricing != "unpriced" && query.Pricing != "priced" {
		return query, fmt.Errorf("invalid pricing")
	}
	if query.Until > 0 && query.Until <= query.From {
		return query, fmt.Errorf("invalid time range")
	}
	return query, nil
}

type ledgerPage struct {
	Requests []ledgerEntry `json:"requests"`
	Page     int64         `json:"page"`
	Size     int64         `json:"page_size"`
	Total    int64         `json:"total"`
	Priced   int64         `json:"priced"`
	Snapshot int64         `json:"snapshot"`
}

func (tracker *usageTracker) pageRequests(ctx context.Context, query ledgerQuery) (ledgerPage, error) {
	result := ledgerPage{Page: query.Page, Size: query.Size}
	tx, err := tracker.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM request_ledger`).Scan(&result.Snapshot); err != nil {
		return result, err
	}
	if query.Snapshot >= 0 {
		result.Snapshot = min(result.Snapshot, query.Snapshot)
	}
	conditions := []string{"id<=?", "id>?"}
	args := []any{result.Snapshot, query.After}
	add := func(condition string, value any) {
		conditions = append(conditions, condition)
		args = append(args, value)
	}
	if query.Key != 0 {
		add("key_id=?", query.Key)
	}
	if query.RequestID != "" {
		add("request_id=? AND request_id<>''", query.RequestID)
	}
	if query.From > 0 {
		add("completed_at>=?", query.From)
	}
	if query.Until > 0 {
		add("completed_at<?", query.Until)
	}
	switch query.Pricing {
	case "priced":
		conditions = append(conditions, "estimated_nano_usd IS NOT NULL")
	case "unpriced":
		conditions = append(conditions, "estimated_nano_usd IS NULL")
	}
	where := " WHERE " + strings.Join(conditions, " AND ")
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(estimated_nano_usd) FROM request_ledger`+where, args...).Scan(&result.Total, &result.Priced); err != nil {
		return result, err
	}
	result.Page = min(result.Page, 1+(max(result.Total, 1)-1)/result.Size)
	result.Requests, err = readLedgerRows(tx.QueryContext(ctx, ledgerSelect+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, result.Size, (result.Page-1)*result.Size)...))
	return result, err
}

func (s *Server) writeLedgerPage(writer http.ResponseWriter, request *http.Request) {
	query, err := parseLedgerQuery(request.URL.Query())
	if err != nil {
		writeAPIError(writer, 400, "invalid_request_error", err.Error(), nil)
		return
	}
	result, err := s.usage.pageRequests(request.Context(), query)
	if err != nil {
		s.usageDBError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, result)
}
