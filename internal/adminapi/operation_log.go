package adminapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"zcode2api/internal/model"
)

const maxLogCaptureBytes = 16 << 10

// captureWriter 捕捉後台 API 回應狀態與內容（上限 16KB），供操作日誌記錄。
type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *captureWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if remain := maxLogCaptureBytes - c.body.Len(); remain > 0 {
		if len(p) > remain {
			c.body.Write(p[:remain])
		} else {
			c.body.Write(p)
		}
	}
	return c.ResponseWriter.Write(p)
}

var (
	reURLCredentials = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^/\s:@]+:)[^@\s/]+@`)
	reBearerToken    = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+`)
	reJWTTriple      = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	reSensitiveJSON  = regexp.MustCompile(`(?i)("([^"]*(token|secret|password|passwd|jwt|cookie|authorization|api[_-]?key|admin[_-]?key|gateway[_-]?key|captcha|verify_param|qr[_-]?(code|url)|login[_-]?url|code_verifier|device[_-]?code|user[_-]?code)[^"]*)"\s*:\s*)"([^"\\]|\\.)*"`)
)

// sanitizeLogText 遮罩日誌中的密碼、代理憑證、Bearer/JWT 等敏感資訊。
func sanitizeLogText(s string) string {
	if s == "" {
		return s
	}
	s = reSensitiveJSON.ReplaceAllString(s, `$1"***"`)
	s = reURLCredentials.ReplaceAllString(s, `$1***@`)
	s = reBearerToken.ReplaceAllString(s, `$1***`)
	s = reJWTTriple.ReplaceAllString(s, `***`)
	return s
}

func (h *Handler) recordOperation(r *http.Request, action string, cw *captureWriter, started time.Time) {
	if h == nil || h.Store == nil {
		return
	}
	status := cw.status
	if status == 0 {
		status = http.StatusOK
	}
	bodyText := cw.body.String()
	var parsed map[string]any
	if bodyText != "" {
		_ = json.Unmarshal([]byte(bodyText), &parsed)
	}
	level := "info"
	statusLabel := "ok"
	message := summarizeOperationResponse(parsed)
	if status >= http.StatusBadRequest {
		statusLabel = "failed"
		level = "warn"
		if status >= http.StatusInternalServerError {
			level = "error"
		}
		message = errorMessageFromBody(parsed, status)
	}
	message = truncateLogText(sanitizeLogText(strings.TrimSpace(message)), 1000)
	if message == "" {
		message = action
	}
	target := truncateLogText(sanitizeLogText(extractOperationTarget(r.URL.Path, parsed)), 200)
	detail := buildOperationDetail(r.Method, r.URL.Path, status, time.Since(started), bodyText)
	_ = h.Store.AddOperationLog(model.OperationLog{
		Time:    time.Now().UTC().Format(time.RFC3339),
		Level:   level,
		Action:  action,
		Target:  target,
		Status:  statusLabel,
		Message: message,
		Detail:  detail,
	})
}

func buildOperationDetail(method, path string, status int, elapsed time.Duration, body string) string {
	ms := elapsed.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	header := fmt.Sprintf("%s %s → HTTP %d（%dms）", method, path, status, ms)
	if strings.TrimSpace(body) == "" {
		return header
	}
	pretty := body
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(body), "", "  "); err == nil {
		pretty = buf.String()
	}
	pretty = sanitizeLogText(pretty)
	return truncateLogText(header+"\n\n"+pretty, 16000)
}

func errorMessageFromBody(body map[string]any, status int) string {
	if body != nil {
		if v, ok := body["detail"]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			if b, err := json.Marshal(v); err == nil {
				return string(b)
			}
		}
		if s, ok := body["message"].(string); ok && s != "" {
			return s
		}
	}
	return fmt.Sprintf("HTTP %d %s", status, http.StatusText(status))
}

func summarizeOperationResponse(body map[string]any) string {
	if body == nil {
		return "完成"
	}
	if msg, ok := body["message"].(string); ok && strings.TrimSpace(msg) != "" {
		return msg
	}
	if okVal, exists := body["ok"]; exists {
		if okBool, isBool := okVal.(bool); isBool && !okBool {
			if d, ok := body["detail"].(string); ok && d != "" {
				return d
			}
			return "失敗"
		}
	}
	if summary, ok := body["summary"].(map[string]any); ok {
		return fmt.Sprintf("成功 %d，失敗 %d", numberValue(summary["ok"]), numberValue(summary["fail"]))
	}
	if n, ok := numberOK(body["added"]); ok {
		return fmt.Sprintf("新增 %d 個賬號", n)
	}
	if n, ok := numberOK(body["deleted"]); ok {
		return fmt.Sprintf("刪除 %d 個賬號", n)
	}
	for _, key := range []string{"results", "outcomes"} {
		if arr, ok := body[key].([]any); ok && len(arr) > 0 {
			okCount := 0
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					if v, _ := m["ok"].(bool); v {
						okCount++
					}
				}
			}
			return fmt.Sprintf("成功 %d，失敗 %d", okCount, len(arr)-okCount)
		}
	}
	return "完成"
}

func numberValue(v any) int {
	if n, ok := numberOK(v); ok {
		return n
	}
	return 0
}

func numberOK(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

func extractOperationTarget(path string, body map[string]any) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	pathTarget := ""
	if len(segments) >= 4 {
		switch segments[2] {
		case "accounts":
			if segments[3] != "" && segments[3] != "batch" && segments[3] != "refresh" {
				pathTarget = segments[3]
			}
		case "proxies":
			if segments[3] != "" && segments[3] != "test-current" && segments[3] != "assign" {
				pathTarget = segments[3]
			}
		case "login":
			if len(segments) >= 5 && segments[3] == "complete" {
				pathTarget = segments[4]
			}
		}
	}
	if body != nil {
		for _, key := range []string{"results", "outcomes"} {
			if arr, ok := body[key].([]any); ok {
				names := uniqueNames(arr)
				if len(names) > 0 {
					return strings.Join(names, ", ")
				}
				if len(arr) > 0 {
					return fmt.Sprintf("%d 個項目", len(arr))
				}
			}
		}
		if m, ok := body["account"].(map[string]any); ok {
			if s := firstString(m, "name", "id"); s != "" {
				return s
			}
		}
		if m, ok := body["profile"].(map[string]any); ok {
			if s := firstString(m, "name", "id"); s != "" {
				return s
			}
		}
		if s := firstString(body, "name", "id", "flow_id"); s != "" {
			return s
		}
	}
	if pathTarget != "" {
		return pathTarget
	}
	switch {
	case len(segments) >= 3 && segments[2] == "settings":
		return "系統設定"
	case len(segments) >= 3 && segments[2] == "claim":
		return "活動套餐"
	case len(segments) >= 3 && segments[2] == "import":
		return "資料匯入"
	}
	return ""
}

func uniqueNames(arr []any) []string {
	seen := map[string]bool{}
	names := make([]string, 0, 3)
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := firstString(m, "account_name", "name", "id")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
		if len(names) >= 3 {
			break
		}
	}
	return names
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func truncateLogText(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…（已截斷）"
}

func (h *Handler) handleListLogs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	items, err := h.Store.ListOperationLogs(
		limit,
		r.URL.Query().Get("level"),
		r.URL.Query().Get("action"),
		r.URL.Query().Get("q"),
	)
	if err != nil {
		writeError500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (h *Handler) handleClearLogs(w http.ResponseWriter, r *http.Request) {
	if err := h.Store.ClearOperationLogs(); err != nil {
		writeError500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
