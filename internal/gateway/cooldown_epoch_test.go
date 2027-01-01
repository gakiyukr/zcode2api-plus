package gateway

import (
	"testing"
	"time"

	"zcode2api/internal/model"
)

func TestCooldownGenerationStaleClear(t *testing.T) {
	f := newFixture(t)
	acc, err := f.st.AddAccount(model.ProviderZai, "epoch-acc", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	MarkAccount(f.st, model.ProviderZai, acc.ID, model.StatusCooling, "older cooldown", now)
	g1 := CooldownGeneration(acc.ID)
	if g1 == 0 {
		t.Fatal("首次冷卻應遞增 generation")
	}
	// 新世代冷卻覆蓋舊世代
	MarkAccountCooling(f.st, model.ProviderZai, acc.ID, "newer cooldown", time.Minute, now)
	g2 := CooldownGeneration(acc.ID)
	if g2 <= g1 {
		t.Fatalf("新冷卻 generation 應更大: %d <= %d", g2, g1)
	}
	if ClearCoolingIfCurrent(f.st, model.ProviderZai, acc.ID, "older cooldown", now) {
		t.Fatal("舊世代原因不應清除目前冷卻")
	}
	if !ClearCoolingIfCurrent(f.st, model.ProviderZai, acc.ID, "newer cooldown", now) {
		t.Fatal("目前世代原因應可清除冷卻")
	}
	a := f.st.Find(model.ProviderZai, acc.ID)
	if a.Status != model.StatusActive || a.CoolingUntil != nil {
		t.Fatalf("清除後應恢復 active: status=%s cooling=%v", a.Status, a.CoolingUntil)
	}
}

func TestModelBudgetFallbackAndUsage(t *testing.T) {
	now := time.Date(2026, 1, 3, 4, 0, 0, 0, time.UTC)
	acc := &model.Account{
		Quota: map[string]map[string]any{
			"GLM-5.4": {
				"remaining": float64(0), "total": float64(1000),
				"period_start": float64(now.Add(-6 * 24 * time.Hour).Unix()),
				"period_end":   float64(now.Add(18 * 24 * time.Hour).Unix()),
			},
			"daily": {
				"model": "GLM-5.4", "remaining": float64(500), "total": float64(1000),
				"period_start": float64(now.Add(-2 * time.Hour).Unix()),
				"period_end":   float64(now.Add(22 * time.Hour).Unix()),
			},
		},
		ExhaustedModels: []string{"GLM-5.4"},
	}
	if !IsDailyBucket(acc.Quota["daily"]) || IsDailyBucket(acc.Quota["GLM-5.4"]) {
		t.Fatal("每日重置桶與一次性桶判別不符")
	}
	b := NewModelBudget()
	d := b.Evaluate(acc, "GLM-5.4", now)
	if !d.Allowed || !d.Fallback {
		t.Fatalf("一次性耗盡應降級到每日重置桶: %+v", d)
	}
	delete(acc.Quota, "daily")
	d2 := b.Evaluate(acc, "GLM-5.4", now)
	if d2.Allowed {
		t.Fatalf("無每日重置桶應拒絕: %+v", d2)
	}
	if n := b.Record("a1", "GLM-5.4", 120, now); n != 120 {
		t.Fatalf("本地用量應累加: %d", n)
	}
	if n := b.Usage("a1", "GLM-5.4", now.Add(24*time.Hour)); n != 0 {
		t.Fatalf("跨日應重置: %d", n)
	}
}
