package claim

import (
	"strings"
	"time"

	"zcode2api/internal/config"
)

// WeekendWindowState 描述北京時間週末活動窗口（週六 00:00 → 週一 00:00）。
type WeekendWindowState struct {
	Active        bool    `json:"active"`
	StartsAt      float64 `json:"starts_at"`
	EndsAt        float64 `json:"ends_at"`
	NextStartsAt  float64 `json:"next_starts_at"`
	UTCOffsetHour float64 `json:"utc_offset_hours"`
}

// WeekendWindow 計算給定時刻所在的（或最近一次的）週末投放窗口。
// 固定 UTC+8（北京時間）避免依賴系統 IANA 時區庫，對齊 AutoZcoder campaign_window。
func WeekendWindow(now time.Time, utcOffsetHours float64) WeekendWindowState {
	offset := time.Duration(utcOffsetHours * float64(time.Hour))
	local := now.UTC().Add(offset)
	daysSince := (int(local.Weekday()) - int(time.Saturday) + 7) % 7
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -daysSince)
	end := start.AddDate(0, 0, 2)
	active := !start.After(local) && local.Before(end)
	nextStart := start
	if !start.After(local) {
		nextStart = start.AddDate(0, 0, 7)
	}
	return WeekendWindowState{
		Active:        active,
		StartsAt:      float64(start.Add(-offset).Unix()),
		EndsAt:        float64(end.Add(-offset).Unix()),
		NextStartsAt:  float64(nextStart.Add(-offset).Unix()),
		UTCOffsetHour: utcOffsetHours,
	}
}

// WeekendOnlyGate 回報是否啟用「僅週末窗口才探測 marketing 投放」門控。
// 上游投放按帳號 impression-dedup，非窗口期 probing 會白白消耗該帳號的卡片。
func WeekendOnlyGate() bool {
	switch strings.ToLower(strings.TrimSpace(config.ClaimWeekendOnly)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// ClaimWindowAllows 回報目前是否允許觸碰 marketing 投放（默認不限制）。
func ClaimWindowAllows(now time.Time) bool {
	if !WeekendOnlyGate() {
		return true
	}
	return WeekendWindow(now, 8).Active
}
