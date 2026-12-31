package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"zcode2api/internal/captcha"
	"zcode2api/internal/config"
	"zcode2api/internal/model"
)

func TestStartPlanBusyHoldWindowAndExpiry(t *testing.T) {
	base := time.Unix(1_000, 0)
	h := &StartPlanBusyHold{N: 3, Window: 10 * time.Second, Hold: 30 * time.Second}
	if h.Held(base) {
		t.Fatal("初始不應處於 hold")
	}
	for i := range 2 {
		if h.RecordCap(base.Add(time.Duration(i) * time.Second)) {
			t.Fatalf("第 %d 次不應啟動 hold", i+1)
		}
	}
	if h.Held(base.Add(2 * time.Second)) {
		t.Fatal("未達 N 不應 hold")
	}
	if !h.RecordCap(base.Add(2 * time.Second)) {
		t.Fatal("第 3 次應啟動 hold")
	}
	if !h.Held(base.Add(3 * time.Second)) {
		t.Fatal("啟動後應處於 hold")
	}
	if got := h.RetryAfter(base.Add(3 * time.Second)); got != 29 {
		t.Fatalf("RetryAfter 應為 29s（until=+32s，now=+3s），實際 %d", got)
	}
	if h.RecordCap(base.Add(4 * time.Second)) {
		t.Fatal("hold 期間不應重複計數或延長")
	}
	if h.Held(base.Add(33 * time.Second)) {
		t.Fatal("hold 到期後應解除")
	}

	// 窗口外的舊紀錄不應累計。
	h2 := &StartPlanBusyHold{N: 3, Window: 10 * time.Second, Hold: 30 * time.Second}
	h2.RecordCap(base)
	h2.RecordCap(base.Add(11 * time.Second))
	h2.RecordCap(base.Add(12 * time.Second))
	if h2.Held(base.Add(12 * time.Second)) {
		t.Fatal("窗口外舊紀錄應被清掉，不應啟動 hold")
	}
}

func TestStartPlanBusyHoldAfterSustainedCaps(t *testing.T) {
	f := newFixture(t)
	oldBrowser := config.CaptchaBrowserEnabled
	config.CaptchaBrowserEnabled = true
	t.Cleanup(func() { config.CaptchaBrowserEnabled = oldBrowser })
	f.cm.SetConfigProvider(func(context.Context) (captcha.Config, error) {
		return captcha.Config{Enabled: true, SceneID: "s", Region: "cn", Prefix: "p"}, nil
	})
	f.cm.SetSolver(stubSolver{token: "tok"})

	acc, err := f.st.AddAccount(model.ProviderZai, "jwt-busy-hold", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	f.respond = func(n int, r *http.Request) (int, http.Header, string) {
		return jsonResp(http.StatusTooManyRequests, `{"code":3008,"msg":"user concurrency limit exceeded"}`)(n, r)
	}

	// 每次請求的第 2 次 3008（1s 重試仍被拒）計 1 次；前 4 次請求尚未達 N=5。
	for i := range 4 {
		status, raw := f.post(t, msgBody(), "sk-test")
		if status != http.StatusTooManyRequests {
			t.Fatalf("第 %d 次請求應為 429: %d %s", i+1, status, raw)
		}
		if strings.Contains(raw, "暫停發送免費 Start Plan") {
			t.Fatalf("第 %d 次請求不應觸發 hold: %s", i+1, raw)
		}
	}
	callsBeforeHold := f.callCount()
	if callsBeforeHold != 12 {
		t.Fatalf("前 4 次請求應各呼叫上游 3 次（共 12），實際 %d", callsBeforeHold)
	}

	status, raw := f.post(t, msgBody(), "sk-test")
	if status != http.StatusTooManyRequests || !strings.Contains(raw, "暫停發送免費 Start Plan") {
		t.Fatalf("第 5 次持續上限應觸發 BUSY_N hold: %d %s", status, raw)
	}
	if got := f.callCount(); got != callsBeforeHold+2 {
		t.Fatalf("第 5 次請求應在觸發 hold 的第 2 次上游呼叫後停止（共 +2），實際 +%d", got-callsBeforeHold)
	}

	// hold 期間 JWT/Start Plan 請求不得再出站，且必須帶 Retry-After。
	body, _ := json.Marshal(msgBody())
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-test")
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("hold 期間應回 429: %d %s", resp.StatusCode, rawBody)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("hold 的 429 應帶 Retry-After")
	}
	if !strings.Contains(string(rawBody), "暫停發送免費 Start Plan") {
		t.Fatalf("hold 回應應說明暫停原因: %s", rawBody)
	}
	if got := f.callCount(); got != callsBeforeHold+2 {
		t.Fatalf("hold 期間不得呼叫上游，實際增加 %d", got-(callsBeforeHold+2))
	}
	if got := f.st.Find(model.ProviderZai, acc.ID); got.Status != model.StatusActive {
		t.Fatalf("併發 hold 不得標記帳號 cooling/invalid: %s", got.Status)
	}

	// API Key / Coding Plan 帳號不受 Start Plan hold 影響。
	if _, err := f.st.AddAccount(model.ProviderZai, "apikey-bypass", "sk-apikey"); err != nil {
		t.Fatal(err)
	}
	f.respond = func(n int, r *http.Request) (int, http.Header, string) {
		if r.Header.Get("x-api-key") != "sk-apikey" {
			return jsonResp(http.StatusInternalServerError, `{"error":"expected api key channel"}`)(n, r)
		}
		return jsonResp(http.StatusOK, okUpstreamJSON)(n, r)
	}
	status, raw = f.post(t, msgBody(), "sk-test")
	if status != http.StatusOK || !strings.Contains(raw, "msg_1") {
		t.Fatalf("hold 期間 API Key 通道應照常可用: %d %s", status, raw)
	}
}
