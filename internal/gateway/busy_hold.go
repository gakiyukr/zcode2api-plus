// Start Plan 進程級併發 hold（對齊 magpie busyHold）。
//
// 同一個免費 Start Plan 請求在 1 秒後重試仍被 3008/3009/3010 拒絕，代表上游
// 併發上限持續；一分鐘內累計 5 次這種持續拒絕，數分鐘後邊緣防火牆會以 405
// 封鎖整個出口。hold 期間只暫停 zcode.z.ai 的 Start Plan（JWT）請求，
// API Key / Coding Plan 不受影響。
package gateway

import (
	"fmt"
	"sync"
	"time"

	"zcode2api/internal/config"
)

const (
	defaultBusyHoldN      = 5
	defaultBusyWindow     = 60 * time.Second
	defaultBusyHoldPeriod = 3 * time.Minute
)

// StartPlanBusyHold 記錄持續併發上限並在達門檻後暫停 Start Plan 請求。
type StartPlanBusyHold struct {
	mu sync.Mutex

	hits  []time.Time
	until time.Time

	N      int
	Window time.Duration
	Hold   time.Duration
}

// NewStartPlanBusyHold 以目前 config 建立 hold。
func NewStartPlanBusyHold() *StartPlanBusyHold {
	return &StartPlanBusyHold{
		N:      config.StartPlanBusyHoldN,
		Window: time.Duration(config.StartPlanBusyWindowSecs) * time.Second,
		Hold:   time.Duration(config.StartPlanBusyHoldSecs) * time.Second,
	}
}

func (h *StartPlanBusyHold) n() int {
	if h == nil || h.N <= 0 {
		return defaultBusyHoldN
	}
	return h.N
}

func (h *StartPlanBusyHold) window() time.Duration {
	if h == nil || h.Window <= 0 {
		return defaultBusyWindow
	}
	return h.Window
}

func (h *StartPlanBusyHold) hold() time.Duration {
	if h == nil || h.Hold <= 0 {
		return defaultBusyHoldPeriod
	}
	return h.Hold
}

// Held 回報 now 是否仍在 hold 期間。
func (h *StartPlanBusyHold) Held(now time.Time) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return now.Before(h.until)
}

// RecordCap 記錄一次「1s 重試仍被 3008/3009/3010 拒絕」的持續併發上限。
// hold 期間不計數；窗口外的舊紀錄會被清掉；達到 N 次時啟動 hold 並回傳 true。
func (h *StartPlanBusyHold) RecordCap(now time.Time) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if now.Before(h.until) {
		return false
	}
	window := h.window()
	h.hits = append(h.hits, now)
	cutoff := 0
	for cutoff < len(h.hits) && now.Sub(h.hits[cutoff]) > window {
		cutoff++
	}
	if cutoff > 0 {
		h.hits = append(h.hits[:0], h.hits[cutoff:]...)
	}
	if len(h.hits) >= h.n() {
		h.until = now.Add(h.hold())
		h.hits = nil
		return true
	}
	return false
}

// RetryAfter 回傳 hold 剩餘秒數（向上取整，至少 1）；未 hold 時回傳 0。
func (h *StartPlanBusyHold) RetryAfter(now time.Time) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !now.Before(h.until) {
		return 0
	}
	wait := int((h.until.Sub(now) + time.Second - 1) / time.Second)
	if wait < 1 {
		wait = 1
	}
	return wait
}

// Reset 清空 hold 與計數（測試與管理重置用）。
func (h *StartPlanBusyHold) Reset() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.hits = nil
	h.until = time.Time{}
	h.mu.Unlock()
}

// Message 回傳 hold 期間給客戶端的說明。
func (h *StartPlanBusyHold) Message(now time.Time) string {
	wait := h.RetryAfter(now)
	if wait <= 0 {
		wait = 1
	}
	return fmt.Sprintf("ZCode 在最近一分鐘內連續 %d 次以併發上限拒絕 Start Plan 請求，且 1 秒後重試仍被拒。為避免上游防火牆封鎖目前出口，網關暫停發送免費 Start Plan 請求 %d 秒；請減少同時執行的 agent，或改用 Coding Plan 模型。", h.n(), wait)
}

// StartPlanBusyMessage 以預設 N 產生 hold 訊息（async 等跨包呼叫用）。
func StartPlanBusyMessage(wait int) string {
	if wait <= 0 {
		wait = 1
	}
	return fmt.Sprintf("ZCode 在最近一分鐘內連續 %d 次以併發上限拒絕 Start Plan 請求，且 1 秒後重試仍被拒。為避免上游防火牆封鎖目前出口，網關暫停發送免費 Start Plan 請求 %d 秒；請減少同時執行的 agent，或改用 Coding Plan 模型。", config.StartPlanBusyHoldN, wait)
}
