package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"zcode2api/internal/model"
	"zcode2api/internal/web"
)

// accountFailure 是一次帳號嘗試的上游失敗摘要；只保留可公開的診斷資訊。
type accountFailure struct {
	AccountID      string `json:"account_id"`
	AccountName    string `json:"account_name"`
	Mode           string `json:"mode,omitempty"`
	UpstreamStatus int    `json:"upstream_status,omitempty"`
	UpstreamCode   string `json:"upstream_code,omitempty"`
	UpstreamError  string `json:"upstream_error,omitempty"`
}

// accountDiagnostic 是 503/429 錯誤回應與日誌中的帳號診斷列。
type accountDiagnostic struct {
	AccountID      string   `json:"account_id"`
	AccountName    string   `json:"account_name"`
	Mode           string   `json:"mode,omitempty"`
	Status         string   `json:"status,omitempty"`
	ModelStatus    string   `json:"model_status,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	CoolingUntil   *float64 `json:"cooling_until,omitempty"`
	UpstreamStatus int      `json:"upstream_status,omitempty"`
	UpstreamCode   string   `json:"upstream_code,omitempty"`
	UpstreamError  string   `json:"upstream_error,omitempty"`
	Reason         string   `json:"reason,omitempty"`
}

var (
	urlCredRE    = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+@`)
	diagKeySepRE = regexp.MustCompile(`[^a-z0-9]+`)
)

// RedactSecrets 移除已知憑證字串與 URL 使用者資訊，避免上游原文回傳給下游。
func RedactSecrets(text string, secrets []string) string {
	for _, secret := range secrets {
		if len(secret) >= 8 {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	return urlCredRE.ReplaceAllString(text, "${1}<redacted>@")
}

// redactDiagValue 遞迴遮罩敏感鍵值（對齊 7sen1ot/zcode2api 的 FailureDetail）。
func redactDiagValue(value any, secrets []string) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			name := diagKeySepRE.ReplaceAllString(strings.ToLower(key), "")
			sensitive := (strings.Contains(name, "token") && !strings.Contains(name, "tokens")) ||
				strings.Contains(name, "password") || strings.Contains(name, "secret") ||
				strings.Contains(name, "cookie") || strings.Contains(name, "authorization") ||
				strings.Contains(name, "apikey") || strings.Contains(name, "verifyparam")
			if sensitive {
				out[key] = "[REDACTED]"
			} else {
				out[key] = redactDiagValue(item, secrets)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactDiagValue(item, secrets)
		}
		return out
	case string:
		return RedactSecrets(v, secrets)
	default:
		return value
	}
}

// accountSecrets 收集帳號憑證與代理 URL 密碼，供診斷文字遮罩。
func accountSecrets(acc *model.Account) []string {
	var secrets []string
	if acc == nil {
		return secrets
	}
	if acc.JWTToken != nil && strings.TrimSpace(*acc.JWTToken) != "" {
		secrets = append(secrets, *acc.JWTToken)
	}
	if acc.APIKey != nil && strings.TrimSpace(*acc.APIKey) != "" {
		secrets = append(secrets, *acc.APIKey)
	}
	if acc.ProxyURL != nil {
		if u, err := url.Parse(*acc.ProxyURL); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				secrets = append(secrets, pass)
			}
			if user := u.User.Username(); user != "" {
				secrets = append(secrets, user)
			}
		}
	}
	return secrets
}

// sanitizeDiagText 清洗上游/帳號錯誤文字：JSON 結構遞迴遮罩敏感鍵、移除已知
// 憑證與 URL 憑證、壓平換行並截斷。
func sanitizeDiagText(s string, max int, secrets ...string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(s), &payload); err == nil {
		if redacted := redactDiagValue(payload, secrets); redacted != nil {
			if b, err := json.Marshal(redacted); err == nil {
				s = string(b)
			}
		}
	} else {
		s = RedactSecrets(s, secrets)
	}
	s = strings.Join(strings.Fields(s), " ")
	if max > 0 && utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = string(r[:max]) + "…"
	}
	return s
}

func failureFromUpstream(acc *model.Account, status int, text string) *accountFailure {
	if acc == nil {
		return nil
	}
	secrets := accountSecrets(acc)
	msg := MessageFromJSON(text, []byte(text))
	if strings.TrimSpace(msg) == "" && status > 0 {
		msg = http.StatusText(status)
	}
	return &accountFailure{
		AccountID:      acc.ID,
		AccountName:    acc.Name,
		Mode:           acc.Mode,
		UpstreamStatus: status,
		UpstreamCode:   UpstreamBusinessCode(text),
		UpstreamError:  sanitizeDiagText(msg, 300, secrets...),
	}
}

func failureFromError(acc *model.Account, msg string) *accountFailure {
	if acc == nil {
		return nil
	}
	return &accountFailure{
		AccountID:     acc.ID,
		AccountName:   acc.Name,
		Mode:          acc.Mode,
		UpstreamError: sanitizeDiagText(msg, 300, accountSecrets(acc)...),
	}
}

func failureReason(f *accountFailure) string {
	if f == nil {
		return ""
	}
	parts := make([]string, 0, 3)
	if f.UpstreamStatus > 0 {
		parts = append(parts, fmt.Sprintf("上游 HTTP %d", f.UpstreamStatus))
	}
	if f.UpstreamCode != "" {
		parts = append(parts, "code="+f.UpstreamCode)
	}
	if f.UpstreamError != "" {
		parts = append(parts, f.UpstreamError)
	}
	if len(parts) == 0 {
		return "上游請求失敗"
	}
	return strings.Join(parts, " ")
}

func accountReason(acc *model.Account, status, modelStatus, lastError string, now time.Time) string {
	parts := make([]string, 0, 4)
	add := func(s string) {
		if s == "" {
			return
		}
		for _, p := range parts {
			if p == s {
				return
			}
		}
		parts = append(parts, s)
	}
	if acc.ArchivedAt != nil {
		add("已歸檔")
	}
	if !acc.Enabled {
		add("已停用")
	}
	switch status {
	case model.StatusCooling:
		if acc.CoolingUntil != nil {
			add("冷卻至 " + time.Unix(int64(*acc.CoolingUntil), 0).UTC().Format("2006-01-02T15:04:05Z"))
		} else {
			add("冷卻中")
		}
	case model.StatusInvalid:
		add("憑證無效")
	case model.StatusExhausted:
		add("帳號額度已耗盡")
	case model.StatusDisabled:
		add("已停用")
	}
	switch modelStatus {
	case "absent":
		add("上游未提供此模型")
	case "exhausted":
		add("此模型額度已用完")
	case "disabled":
		add("此模型已停用")
	case "unknown":
		add("尚無額度快照")
	}
	if lastError != "" {
		add(lastError)
	}
	if len(parts) == 0 {
		if modelStatus == "available" {
			add("模型額度可用，但本次未被選中（可能在途或併發上限）")
		} else {
			add("目前不可選")
		}
	}
	return strings.Join(parts, "；")
}

// buildAccountDiagnostics 匯總本請求的上游失敗與帳號池狀態，讓 503/429
// 能直接看到是哪個帳號、什麼上游錯誤。
func (e *Engine) buildAccountDiagnostics(modelName string, failures []*accountFailure, now time.Time) []accountDiagnostic {
	byAccount := make(map[string]*accountFailure, len(failures))
	for _, f := range failures {
		if f != nil && f.AccountID != "" {
			byAccount[f.AccountID] = f
		}
	}
	accounts := e.Store.ListAccounts(model.ProviderZai)
	diags := make([]accountDiagnostic, 0, len(accounts)+len(byAccount))
	seen := make(map[string]bool, len(accounts))
	for _, acc := range accounts {
		if acc == nil {
			continue
		}
		seen[acc.ID] = true
		status := acc.EffectiveStatus(now)
		modelStatus := ""
		if strings.TrimSpace(modelName) != "" {
			modelStatus = acc.ModelAvailability(modelName)
		}
		lastErr := ""
		if acc.LastError != nil {
			lastErr = sanitizeDiagText(*acc.LastError, 300, accountSecrets(acc)...)
		}
		d := accountDiagnostic{
			AccountID:    acc.ID,
			AccountName:  acc.Name,
			Mode:         acc.Mode,
			Status:       status,
			ModelStatus:  modelStatus,
			LastError:    lastErr,
			CoolingUntil: acc.CoolingUntil,
		}
		if f := byAccount[acc.ID]; f != nil {
			d.UpstreamStatus = f.UpstreamStatus
			d.UpstreamCode = f.UpstreamCode
			d.UpstreamError = f.UpstreamError
			d.Reason = failureReason(f)
		} else {
			d.Reason = accountReason(acc, status, modelStatus, lastErr, now)
		}
		diags = append(diags, d)
	}
	for id, f := range byAccount {
		if seen[id] {
			continue
		}
		diags = append(diags, accountDiagnostic{
			AccountID:      f.AccountID,
			AccountName:    f.AccountName,
			Mode:           f.Mode,
			UpstreamStatus: f.UpstreamStatus,
			UpstreamCode:   f.UpstreamCode,
			UpstreamError:  f.UpstreamError,
			Reason:         failureReason(f),
		})
	}
	sort.SliceStable(diags, func(i, j int) bool {
		a, b := diags[i], diags[j]
		af := a.UpstreamStatus != 0 || a.UpstreamCode != "" || a.UpstreamError != ""
		bf := b.UpstreamStatus != 0 || b.UpstreamCode != "" || b.UpstreamError != ""
		if af != bf {
			return af
		}
		aBad := a.ModelStatus != "" && a.ModelStatus != "available"
		bBad := b.ModelStatus != "" && b.ModelStatus != "available"
		if aBad != bBad {
			return aBad
		}
		aStat := a.Status != model.StatusActive
		bStat := b.Status != model.StatusActive
		if aStat != bStat {
			return aStat
		}
		if a.AccountName != b.AccountName {
			return a.AccountName < b.AccountName
		}
		return a.AccountID < b.AccountID
	})
	if len(diags) > 20 {
		diags = diags[:20]
	}
	return diags
}

func formatAccountDiagnostics(diags []accountDiagnostic, limit int) string {
	if len(diags) == 0 {
		return ""
	}
	if limit <= 0 || limit > len(diags) {
		limit = len(diags)
	}
	var b strings.Builder
	for i := 0; i < limit; i++ {
		d := diags[i]
		name := d.AccountName
		if name == "" {
			name = d.AccountID
		}
		fmt.Fprintf(&b, "\n- %s (id=%s, mode=%s, status=%s", name, d.AccountID, d.Mode, d.Status)
		if d.ModelStatus != "" {
			fmt.Fprintf(&b, ", model=%s", d.ModelStatus)
		}
		b.WriteString("): ")
		if d.Reason != "" {
			b.WriteString(d.Reason)
		} else {
			b.WriteString("無可用原因")
		}
	}
	if len(diags) > limit {
		fmt.Fprintf(&b, "\n- … 另有 %d 個帳號", len(diags)-limit)
	}
	return b.String()
}

func inlineDiagnostics(diags []accountDiagnostic, limit int) string {
	s := strings.TrimSpace(formatAccountDiagnostics(diags, limit))
	s = strings.ReplaceAll(s, "\n- ", "；")
	s = strings.TrimPrefix(s, "- ")
	return s
}

// diagnosticErrorResult 產生帶帳號診斷的錯誤回應，並寫入操作日誌。
func (e *Engine) diagnosticErrorResult(reqID string, status int, errType, baseMsg, modelName string, failures []*accountFailure) runResult {
	diags := e.buildAccountDiagnostics(modelName, failures, e.wallNow())
	msg := baseMsg
	if len(diags) > 0 {
		msg += "\n帳號診斷：" + formatAccountDiagnostics(diags, 8)
	}
	body := map[string]any{"error": map[string]any{"message": msg, "type": errType}}
	if len(diags) > 0 {
		body["error"].(map[string]any)["accounts"] = diags
	}
	if summary := inlineDiagnostics(diags, 3); summary != "" {
		web.ReqErr(reqID, fmt.Sprintf("%s；%s", baseMsg, summary))
	} else {
		web.ReqErr(reqID, baseMsg)
	}
	return runResult{Status: status, Body: body}
}

// attachAccountDiagnostics 為既有的 503 錯誤（例如 captcha_required）補上帳號診斷。
func (e *Engine) attachAccountDiagnostics(reqID string, result runResult, modelName string, failures []*accountFailure) runResult {
	if result.Delivered {
		return result
	}
	diags := e.buildAccountDiagnostics(modelName, failures, e.wallNow())
	if len(diags) == 0 {
		return result
	}
	body, ok := result.Body.(map[string]any)
	if !ok {
		return result
	}
	errObj, ok := body["error"].(map[string]any)
	if !ok {
		return result
	}
	if _, exists := errObj["accounts"]; !exists {
		errObj["accounts"] = diags
	}
	if msg, ok := errObj["message"].(string); ok {
		errObj["message"] = msg + "\n帳號診斷：" + formatAccountDiagnostics(diags, 8)
	}
	if summary := inlineDiagnostics(diags, 3); summary != "" {
		web.ReqErr(reqID, summary)
	}
	return result
}

// withAccountInErrorBody 在透傳的上游錯誤體上附加帳號標識（不覆蓋原有欄位）。
func withAccountInErrorBody(body any, acc *model.Account) any {
	if acc == nil {
		return body
	}
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	account := map[string]any{"id": acc.ID, "name": acc.Name, "mode": acc.Mode}
	if errObj, ok := m["error"].(map[string]any); ok {
		if _, exists := errObj["account"]; !exists {
			errObj["account"] = account
		}
		return m
	}
	if _, exists := m["account"]; !exists {
		m["account"] = account
	}
	return m
}

// noAvailableResult 統一的「無可用帳號」503，附上帳號池狀態與本請求上游錯誤。
func (e *Engine) noAvailableResult(reqID, modelName string, failures []*accountFailure) runResult {
	if modelName != "" {
		return e.diagnosticErrorResult(reqID, http.StatusServiceUnavailable, "no_available_account",
			fmt.Sprintf("模型 %s 目前無可用帳號（帳號未提供此模型或額度已用完），請在後台檢查帳號狀態", modelName),
			modelName, failures)
	}
	return e.diagnosticErrorResult(reqID, http.StatusServiceUnavailable, "no_available_account",
		"所有帳號均不可用或額度已用完，請在後台檢查帳號狀態", modelName, failures)
}
