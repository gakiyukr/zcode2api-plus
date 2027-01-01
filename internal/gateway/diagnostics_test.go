package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"zcode2api/internal/model"
)

func TestNoAvailableResultP穿透上游错误与账号(t *testing.T) {
	f := newFixture(t)
	acc, err := f.st.AddAccount(model.ProviderZai, "diag-402", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	f.respond = func(n int, r *http.Request) (int, http.Header, string) {
		return jsonResp(http.StatusPaymentRequired, `{"code":1005,"msg":"GLM-5.4 daily quota exhausted"}`)(n, r)
	}

	status, raw := f.post(t, msgBody(), "sk-test")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("單帳號 402 應回 503: %d %s", status, raw)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("回應非合法 JSON: %v\n%s", err, raw)
	}
	errObj := parsed["error"].(map[string]any)
	msg := errObj["message"].(string)
	for _, want := range []string{"GLM-5.4", "diag-402", "HTTP 402", "1005", "daily quota exhausted"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("錯誤訊息缺少 %q: %s", want, msg)
		}
	}
	accounts, ok := errObj["accounts"].([]any)
	if !ok || len(accounts) == 0 {
		t.Fatalf("error.accounts 應包含帳號診斷: %s", raw)
	}
	first := accounts[0].(map[string]any)
	if first["account_id"] != acc.ID || first["account_name"] != "diag-402" {
		t.Fatalf("accounts[0] 帳號標識不符: %+v", first)
	}
	if first["upstream_error"] != "GLM-5.4 daily quota exhausted" || first["upstream_code"] != "1005" {
		t.Fatalf("accounts[0] 上游錯誤不符: %+v", first)
	}
}

func TestNoAvailableResultIncludesAccountStatus(t *testing.T) {
	f := newFixture(t)
	acc, err := f.st.AddAccount(model.ProviderZai, "diag-exhausted", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Update(model.ProviderZai, acc.ID, func(a *model.Account) {
		a.MarkModelExhausted("GLM-5.3")
	}); err != nil {
		t.Fatal(err)
	}

	diags := f.eng.buildAccountDiagnostics("GLM-5.3", nil, f.eng.wallNow())
	found := false
	for _, d := range diags {
		if d.AccountID == acc.ID {
			found = true
			if d.ModelStatus != "exhausted" || d.Status != model.StatusActive ||
				!strings.Contains(d.Reason, "此模型額度已用完") {
				t.Fatalf("帳號診斷不符: %+v", d)
			}
		}
	}
	if !found {
		t.Fatalf("診斷清單缺少帳號 %s: %+v", acc.ID, diags)
	}
}

func TestSanitizeDiagTextRedactsURLCredentials(t *testing.T) {
	got := sanitizeDiagText("  proxy socks5://user:pass@127.0.0.1:1080 failed\nnext line ", 80)
	if got != "proxy socks5://<redacted>@127.0.0.1:1080 failed next line" {
		t.Fatalf("憑證清洗或壓平不符: %q", got)
	}
	got = sanitizeDiagText(strings.Repeat("甲", 10), 5)
	if got != "甲甲甲甲甲…" {
		t.Fatalf("截斷不符: %q", got)
	}
}

func TestDiagnosticErrorResultIncludesUpstreamFailure(t *testing.T) {
	f := newFixture(t)
	acc, err := f.st.AddAccount(model.ProviderZai, "diag-upstream-500", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	failure := failureFromUpstream(acc, 500, `{"error":{"message":"internal boom"}}`)
	res := f.eng.diagnosticErrorResult("diag-req", http.StatusServiceUnavailable, "no_available_account",
		"模型 GLM-5.3 目前無可用帳號", "GLM-5.3", []*accountFailure{failure})
	body := res.Body.(map[string]any)["error"].(map[string]any)
	msg := body["message"].(string)
	for _, want := range []string{"diag-upstream-500", acc.ID, "HTTP 500", "internal boom"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("錯誤訊息缺少 %q: %s", want, msg)
		}
	}
	accounts, ok := body["accounts"].([]accountDiagnostic)
	if !ok || len(accounts) == 0 || accounts[0].UpstreamError != "internal boom" {
		t.Fatalf("error.accounts 應包含上游錯誤: %+v", body["accounts"])
	}
}

func TestRedactSecretsStructuredAndKnown(t *testing.T) {
	got := sanitizeDiagText(`{"error":{"message":"bad jwt eyJhbGciOiJ9","api_key":"sk-secret-123","tokens":42}}`, 300, "eyJhbGciOiJ9")
	if strings.Contains(got, "sk-secret-123") || strings.Contains(got, "eyJhbGciOiJ9") {
		t.Fatalf("憑證未遮罩: %s", got)
	}
	if !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, `"tokens":42`) {
		t.Fatalf("結構化遮罩不符: %s", got)
	}
}
