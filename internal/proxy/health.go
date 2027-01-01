package proxy

import (
	"net/url"
	"sync"
	"time"
)

// Health 是單一代理出口的品質評分（對齊 AutoZcoder proxy_pool 的 health score：
// 一次失敗加一分、一次通過減一分，避免偶發抖動直接淘汰好線路）。
type Health struct {
	URL       string    `json:"url"`
	Score     int       `json:"score"`
	Successes int       `json:"successes"`
	Failures  int       `json:"failures"`
	LatencyMs float64   `json:"latency_ms"`
	LastOK    time.Time `json:"last_ok"`
	Country   string    `json:"country,omitempty"`
	MITM      bool      `json:"mitm"`
}

var healthMu sync.Mutex
var healthMap = map[string]*Health{}

// sanitizeURL 去掉代理 URL 中的憑證做健康表鍵，避免密碼進日誌／診斷。
func sanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = nil
	return u.String()
}

// RecordHealth 記錄一次代理探測結果並更新品質分數與延遲均值。
func RecordHealth(rawURL string, ok bool, latency time.Duration, country string, mitm bool) Health {
	key := sanitizeURL(rawURL)
	healthMu.Lock()
	defer healthMu.Unlock()
	h := healthMap[key]
	if h == nil {
		h = &Health{URL: key, Country: country}
		healthMap[key] = h
	}
	if country != "" {
		h.Country = country
	}
	h.MITM = mitm
	ms := float64(latency) / float64(time.Millisecond)
	if ok {
		h.Successes++
		h.Score = max(0, h.Score-1)
		h.LastOK = time.Now()
		if h.LatencyMs == 0 {
			h.LatencyMs = ms
		} else {
			h.LatencyMs = h.LatencyMs*0.7 + ms*0.3
		}
	} else {
		h.Failures++
		h.Score++
	}
	return *h
}

// HealthSnapshot 回傳代理的品質快照；未記錄過時回傳零值。
func HealthSnapshot(rawURL string) Health {
	healthMu.Lock()
	defer healthMu.Unlock()
	if h := healthMap[sanitizeURL(rawURL)]; h != nil {
		return *h
	}
	return Health{URL: sanitizeURL(rawURL)}
}
