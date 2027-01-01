package gateway

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxRetryAfter = 60 * time.Second

// RetryAfterDuration 解析上游 Retry-After-ms / Retry-After（秒數或 HTTP-date），
// 對齊 AutoZcoder 的 model_retry.retry_after_seconds；缺頭或無效值回傳 0。
func RetryAfterDuration(h http.Header, now time.Time) time.Duration {
	if h == nil {
		return 0
	}
	for key, scale := range map[string]time.Duration{
		"Retry-After-Ms": time.Millisecond,
		"Retry-After":    time.Second,
	} {
		raw := strings.TrimSpace(h.Get(key))
		if raw == "" {
			continue
		}
		if secs, err := strconv.ParseFloat(raw, 64); err == nil {
			if !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs >= 0 {
				d := time.Duration(secs * float64(scale))
				if d > maxRetryAfter {
					d = maxRetryAfter
				}
				return d
			}
			continue
		}
		if key == "Retry-After" {
			if t, err := http.ParseTime(raw); err == nil {
				d := t.Sub(now)
				if d < 0 {
					d = 0
				}
				if d > maxRetryAfter {
					d = maxRetryAfter
				}
				return d
			}
		}
	}
	return 0
}

// IsModelOverload 判斷是否為上游模型過載（529 / 1305 / overloaded_error）。
func IsModelOverload(status int, text string) bool {
	code := UpstreamBusinessCode(text)
	return status == 529 || upstreamOverloadCodes[code] ||
		ClassifyUpstreamCode(code) == "overload" ||
		strings.Contains(strings.ToLower(text), "overloaded_error")
}
