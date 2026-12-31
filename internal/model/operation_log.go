package model

// OperationLog 後台操作日誌（持久化於 SQLite operation_logs 表）。
type OperationLog struct {
	ID      int64  `json:"id"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Detail  string `json:"detail"`
}
