package proxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"sort"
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

// SortedByHealth 依「分數低 → 延遲低 → 無 MITM」排序代理候選，最佳在前。
func SortedByHealth(candidates []string) []string {
	out := append([]string(nil), candidates...)
	healthMu.Lock()
	score := func(raw string) (int, float64) {
		if h := healthMap[sanitizeURL(raw)]; h != nil {
			return h.Score, h.LatencyMs
		}
		return 0, 0
	}
	healthMu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		si, li := score(out[i])
		sj, lj := score(out[j])
		if si != sj {
			return si < sj
		}
		if li != lj {
			return li < lj
		}
		return out[i] < out[j]
	})
	return out
}

// PrefilterTCP 以 TCP 撥號預篩代理候選（AutoZcoder proxy_pool 的第一道關卡）。
func PrefilterTCP(rawURL string, timeout time.Duration) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return errBadProxyURL{}
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	conn, err := net.DialTimeout("tcp", u.Host, timeout)
	if err != nil {
		return err
	}
	return conn.Close()
}

type errBadProxyURL struct{}

func (errBadProxyURL) Error() string { return "代理 URL 無效或缺少主机" }

// CheckTargetTLS 透過代理連到目標 HTTPS 端點，回傳是否疑似 MITM（憑證簽發者
// 不在常見公開 CA）與往返延遲；失敗時回傳 error 供健康評分使用。
func CheckTargetTLS(rawURL, targetURL string, timeout time.Duration) (mitm bool, latency time.Duration, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false, 0, err
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	tr := &http.Transport{
		Proxy:           http.ProxyURL(u),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // 僅檢查簽發者，不信任憑證
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	start := time.Now()
	req, err := http.NewRequest(http.MethodHead, targetURL, nil)
	if err != nil {
		return false, 0, err
	}
	resp, err := client.Do(req)
	latency = time.Since(start)
	if err != nil {
		return false, latency, err
	}
	_ = resp.Body.Close()
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		issuer := resp.TLS.PeerCertificates[0].Issuer.CommonName
		switch issuer {
		case "DigiCert Global Root CA", "DigiCert Global Root G2", "GlobalSign", "ISRG Root X1", "Microsoft RSA Root Certificate Authority 2017", "USERTrust RSA Certification Authority":
			return false, latency, nil
		default:
			return true, latency, nil
		}
	}
	return false, latency, nil
}
