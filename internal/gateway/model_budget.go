package gateway

import (
	"strconv"
	"sync"
	"time"

	"zcode2api/internal/model"
)

// ModelBudgetDecision 是單一帳號對指定模型的本地配額判決。
type ModelBudgetDecision struct {
	Allowed  bool
	Fallback bool   // 一次性套餐耗盡，降級到每日重置額度
	Reason   string // 不允許或降級原因
}

const dailyBucketMaxSpan = 36 * time.Hour

// IsDailyBucket 判斷配額列是否為「每日重置」桶（period 跨度 ≤36h）。
func IsDailyBucket(quota map[string]any) bool {
	if quota == nil {
		return false
	}
	start, err1 := toFloat(quota["period_start"])
	end, err2 := toFloat(quota["period_end"])
	if err1 != nil || err2 != nil || end <= start {
		return false
	}
	return time.Duration((end-start)*float64(time.Second)) <= dailyBucketMaxSpan
}

// DailyFallbackForModel 在模型的一次性配額耗盡時，檢查是否存在仍有餘額的
// 每日重置桶（對齊 noteveno/zcodebridge 的 isDailyBucket + daily fallback）。
func DailyFallbackForModel(acc *model.Account, modelName string) bool {
	if acc == nil {
		return false
	}
	for _, quota := range acc.QuotaEntriesForModel(modelName) {
		if !IsDailyBucket(quota) {
			continue
		}
		if v, err := toFloat(quota["remaining"]); err == nil && v > 0 {
			return true
		}
	}
	return false
}

func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case string:
		return strconv.ParseFloat(n, 64)
	default:
		return 0, strconv.ErrSyntax
	}
}

// ModelBudget 追蹤每個 (帳號, 模型) 的本地當日用量，並在配額耗盡時判斷
// 能否降級到每日重置桶。未知配額（unknown）永不阻擋請求，由上游作最終裁決。
type ModelBudget struct {
	mu    sync.Mutex
	day   string
	usage map[string]int
}

// NewModelBudget 建立本地配額追蹤器。
func NewModelBudget() *ModelBudget {
	return &ModelBudget{usage: map[string]int{}}
}

func budgetDay(now time.Time) string {
	return now.UTC().Add(8 * time.Hour).Format("2006-01-02")
}

func budgetKey(accountID, modelName string) string {
	return accountID + "\x00" + modelName
}

// Evaluate 依帳號額度快照與本地用量判決模型是否可調度。
func (b *ModelBudget) Evaluate(acc *model.Account, modelName string, now time.Time) ModelBudgetDecision {
	if acc == nil || modelName == "" {
		return ModelBudgetDecision{Allowed: true}
	}
	switch acc.ModelAvailability(modelName) {
	case "available", "unknown":
		return ModelBudgetDecision{Allowed: true}
	case "exhausted":
		if DailyFallbackForModel(acc, modelName) {
			return ModelBudgetDecision{Allowed: true, Fallback: true,
				Reason: "一次性套餐額度已用完，降級至每日重置額度"}
		}
		return ModelBudgetDecision{Allowed: false, Reason: "上游配額快照顯示此模型額度已用完"}
	case "disabled":
		return ModelBudgetDecision{Allowed: false, Reason: "此模型已停用"}
	case "absent":
		return ModelBudgetDecision{Allowed: false, Reason: "帳號未提供此模型"}
	default:
		return ModelBudgetDecision{Allowed: true}
	}
}

// Record 累加一次成功請求的輸出 token 用量（按北京時間自然日重置）。
func (b *ModelBudget) Record(accountID, modelName string, tokens int, now time.Time) int {
	if b == nil || accountID == "" || tokens <= 0 {
		return 0
	}
	day := budgetDay(now)
	key := budgetKey(accountID, modelName)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.day != day {
		b.day = day
		b.usage = map[string]int{}
	}
	b.usage[key] += tokens
	return b.usage[key]
}

// Usage 回傳指定 (帳號, 模型) 的當日本地累計輸出 token。
func (b *ModelBudget) Usage(accountID, modelName string, now time.Time) int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.day != budgetDay(now) {
		return 0
	}
	return b.usage[budgetKey(accountID, modelName)]
}
