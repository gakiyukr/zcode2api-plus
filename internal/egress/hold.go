// Package egress 管理出站出口（直連或帳號代理）的健康巡檢與邊緣熔斷。
//
// 與 gateway 共用同一份熔斷表：巡檢命中 WAF 攔截頁時提前隔離出口，
// 不必等真實對話請求踩雷；gateway 的 HoldEdgeFor / EdgeHeldFor 委派到這裡。
package egress

import (
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"zcode2api/internal/model"
)

const (
	// edgeProbeMin / edgeProbeMax 是邊緣封鎖後巡檢探針的指數退避區間（對齊 AutoZcoder）。
	edgeProbeMin = 60 * time.Second
	edgeProbeMax = 30 * time.Minute
)

var holdMap sync.Map // key -> until unix nano

type edgeBlockState struct {
	mu          sync.Mutex
	consecutive int
	nextProbe   time.Time
}

var edgeBlocks sync.Map // key -> *edgeBlockState

// NormalizeKey 把空出口統一為 direct，避免直連被拆成多個桶。
func NormalizeKey(key string) string {
	if strings.TrimSpace(key) == "" {
		return "direct"
	}
	return key
}

// AccountKey 取得帳號對應的出口鍵：有 proxy_url 用代理 URL，否則 direct。
func AccountKey(acc *model.Account) string {
	if acc != nil && acc.ProxyURL != nil {
		if u := strings.TrimSpace(*acc.ProxyURL); u != "" {
			return u
		}
	}
	return "direct"
}

// HoldFor 隔離指定出口，duration 內不再向其上遊發送請求。
func HoldFor(key string, duration time.Duration, now time.Time) {
	now = now.Round(0)
	holdMap.Store(NormalizeKey(key), now.Add(duration).UnixNano())
}

// IsHeld 判斷出口目前是否處於熔斷期。
func IsHeld(key string, now time.Time) bool {
	now = now.Round(0)
	v, ok := holdMap.Load(NormalizeKey(key))
	if !ok {
		return false
	}
	until, _ := v.(int64)
	return until > 0 && now.UnixNano() < until
}

// NoteEdgeBlock 記錄一次邊緣封鎖，回傳帶 jitter 的下次探測間隔（60s 起、
// 每次翻倍至 30min），避免多個閘道同步 Hammer 探針。
func NoteEdgeBlock(key string, now time.Time) time.Duration {
	now = now.Round(0)
	k := NormalizeKey(key)
	state, _ := edgeBlocks.LoadOrStore(k, &edgeBlockState{})
	st := state.(*edgeBlockState)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.consecutive++
	backoff := edgeProbeMin << min(st.consecutive-1, 9)
	if backoff > edgeProbeMax {
		backoff = edgeProbeMax
	}
	jitter := 0.8 + rand.Float64()*0.4
	delay := time.Duration(float64(backoff) * jitter)
	st.nextProbe = now.Add(delay)
	return delay
}

// NextEdgeProbe 回傳該出口下次允許探測的時間；未封鎖則回傳零值。
func NextEdgeProbe(key string) time.Time {
	v, ok := edgeBlocks.Load(NormalizeKey(key))
	if !ok {
		return time.Time{}
	}
	st := v.(*edgeBlockState)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.nextProbe
}

// ClearEdgeBlock 在出口恢復正常後清除退避狀態。
func ClearEdgeBlock(key string) {
	edgeBlocks.Delete(NormalizeKey(key))
}
