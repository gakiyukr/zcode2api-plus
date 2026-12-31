package store

import (
	"strings"
	"time"

	"zcode2api/internal/model"
)

const (
	operationLogLimit     = 5000
	operationLogMaxLen    = 16384
	operationLogMsgMax    = 1024
	operationLogTargetMax = 256
)

// AddOperationLog 寫入一筆後台操作日誌，並裁切超過上限的舊記錄。
// 日誌失敗不應影響業務請求，呼叫端可忽略回傳錯誤。
func (s *Store) AddOperationLog(entry model.OperationLog) error {
	if entry.Time == "" {
		entry.Time = time.Now().UTC().Format(time.RFC3339)
	}
	if entry.Level == "" {
		entry.Level = "info"
	}
	entry.Action = truncateRunes(strings.TrimSpace(entry.Action), operationLogTargetMax)
	entry.Target = truncateRunes(strings.TrimSpace(entry.Target), operationLogTargetMax)
	entry.Status = truncateRunes(strings.TrimSpace(entry.Status), 32)
	entry.Message = truncateRunes(strings.TrimSpace(entry.Message), operationLogMsgMax)
	entry.Detail = truncateRunes(entry.Detail, operationLogMaxLen)
	_, err := s.db.Exec(
		`INSERT INTO operation_logs (time, level, action, target, status, message, detail) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		entry.Time, entry.Level, entry.Action, entry.Target, entry.Status, entry.Message, entry.Detail,
	)
	if err != nil {
		return err
	}
	// 只保留最近 operationLogLimit 筆；以主鍵區間刪除，代價低。
	_, _ = s.db.Exec(
		`DELETE FROM operation_logs WHERE id <= (SELECT COALESCE(MAX(id), 0) - ? FROM operation_logs)`,
		operationLogLimit,
	)
	return nil
}

// ListOperationLogs 依條件查詢操作日誌（新到舊）。
func (s *Store) ListOperationLogs(limit int, level, action, query string) ([]model.OperationLog, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	var where []string
	var args []any
	if v := strings.TrimSpace(level); v != "" {
		where = append(where, "level = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(action); v != "" {
		where = append(where, "action = ?")
		args = append(args, v)
	}
	if q := strings.TrimSpace(query); q != "" {
		where = append(where, "(instr(target, ?) > 0 OR instr(message, ?) > 0 OR instr(detail, ?) > 0 OR instr(action, ?) > 0)")
		args = append(args, q, q, q, q)
	}
	sql := `SELECT id, time, level, action, target, status, message, detail FROM operation_logs`
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	sql += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]model.OperationLog, 0)
	for rows.Next() {
		var item model.OperationLog
		if err := rows.Scan(&item.ID, &item.Time, &item.Level, &item.Action, &item.Target, &item.Status, &item.Message, &item.Detail); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ClearOperationLogs 清空所有操作日誌。
func (s *Store) ClearOperationLogs() error {
	_, err := s.db.Exec(`DELETE FROM operation_logs`)
	return err
}

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…（已截斷）"
}
