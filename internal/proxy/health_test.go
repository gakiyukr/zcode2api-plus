package proxy

import (
	"testing"
	"time"
)

func TestProxyHealthScore(t *testing.T) {
	good := "http://user:secret@1.2.3.4:8080"
	bad := "http://5.6.7.8:8080"
	RecordHealth(good, true, 80*time.Millisecond, "US", false)
	RecordHealth(bad, false, 2*time.Second, "", false)
	RecordHealth(bad, false, 2*time.Second, "", false)
	h := HealthSnapshot(good)
	if h.Score != 0 || h.URL != "http://1.2.3.4:8080" || h.Country != "US" {
		t.Fatalf("健康快照不符: %+v", h)
	}
	if HealthSnapshot(bad).Score != 2 {
		t.Fatalf("兩次失敗應記 2 分: %+v", HealthSnapshot(bad))
	}
}
