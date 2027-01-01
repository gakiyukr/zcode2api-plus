package claim

import (
	"testing"
	"time"
)

func TestWeekendWindow(t *testing.T) {
	// 2026-01-03 是週六（北京時間）
	sat := time.Date(2026, 1, 3, 0, 30, 0, 0, time.UTC)
	w := WeekendWindow(sat, 8)
	if !w.Active {
		t.Fatalf("週六 00:30 北京時間應在窗口內: %+v", w)
	}
	if w.EndsAt <= w.StartsAt || w.NextStartsAt <= w.StartsAt {
		t.Fatalf("窗口時間戳异常: %+v", w)
	}
	wed := time.Date(2026, 1, 7, 12, 0, 0, 0, time.UTC)
	w2 := WeekendWindow(wed, 8)
	if w2.Active {
		t.Fatalf("週三不應在窗口內: %+v", w2)
	}
	if w2.NextStartsAt <= float64(wed.Unix()) {
		t.Fatalf("下次開啟應在未來: %+v", w2)
	}
}
