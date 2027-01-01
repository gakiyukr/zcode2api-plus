package gateway

import (
	"sync"
	"sync/atomic"
	"time"

	"zcode2api/internal/model"
	"zcode2api/internal/store"
)

// cooldownEpoch 以單調遞增 generation 隔離同一帳號的新舊冷卻：
// 舊世代的探測／裸 429 平反不能清除新世代剛標記的冷卻
// （對齊 7sen1ot/zcode2api upstream_cooldown.generation）。
type cooldownEpoch struct {
	gen       atomic.Uint64
	coolingAt atomic.Uint64 // 最近一次進入冷卻時的 generation
}

var cooldownEpochs sync.Map // accountID -> *cooldownEpoch

func epochFor(id string) *cooldownEpoch {
	v, _ := cooldownEpochs.LoadOrStore(id, &cooldownEpoch{})
	return v.(*cooldownEpoch)
}

// CooldownGeneration 回傳帳號目前的冷卻世代序號。
func CooldownGeneration(id string) uint64 {
	return epochFor(id).gen.Load()
}

// BumpCooldownGeneration 在帳號進入冷卻時遞增世代，回傳新世代序號。
func BumpCooldownGeneration(id string) uint64 {
	e := epochFor(id)
	n := e.gen.Add(1)
	e.coolingAt.Store(n)
	return n
}

// ClearCoolingIfCurrent 僅在帳號仍處於最近一次冷卻世代（且已過冷卻期或
// 明確平反）時清除冷卻狀態；若其間已標記新冷卻則不覆蓋。
func ClearCoolingIfCurrent(st *store.Store, provider, id, reason string, now time.Time) bool {
	e := epochFor(id)
	if e.gen.Load() != e.coolingAt.Load() {
		return false
	}
	cleared := false
	_ = st.Update(provider, id, func(acc *model.Account) {
		if acc.Status == model.StatusCooling && acc.LastError != nil && *acc.LastError == reason {
			acc.Status = model.StatusActive
			acc.CoolingUntil = nil
			acc.LastError = nil
			cleared = true
		}
	})
	return cleared
}
