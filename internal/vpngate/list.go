// Package vpngate 提供兩種以 VPN Gate（https://www.vpngate.net/）免費志工節點為基礎的出口：
//
//  1. 直接出口：建立 OpenVPN 隧道後以本機 SOCKS5 提供給帳號池，流量由該節點出去。
//  2. WARP 前置通道：先在目標國家的 VPN Gate 節點上建立 OpenVPN 隧道，讓 WARP 工作階段
//     經該隧道建立（Cloudflare 據此分配該國出口），再把同一條 WARP 連線遷移回本機直連。
//
// OpenVPN 用戶端使用倉庫內 third_party/minivpn（GPL-3.0，已修補中繼憑證驗證與
// P_DATA_V1 封包框架）；IP 堆疊使用 wireguard-go 的 userspace netstack，不需要 TUN 權限。
package vpngate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultAPIURL 是 VPN Gate 公開伺服器清單 API。
const DefaultAPIURL = "https://www.vpngate.net/api/iphone/"

// maxListBytes 限制清單回應大小；正常清單數百 KB。
const maxListBytes = 32 << 20

// Server 是清單中的一個 VPN Gate 節點。
type Server struct {
	HostName      string
	IP            string
	Score         int
	Ping          int
	Speed         int64
	CountryLong   string
	CountryShort  string
	Sessions      int
	OpenVPNConfig []byte
}

// ErrInvalidConfig 表示 VPN Gate 出口參數不合法。
var ErrInvalidConfig = errors.New("VPN Gate 設定無效")

var (
	apiURL     = DefaultAPIURL
	httpClient = &http.Client{
		Timeout: 45 * time.Second,
	}
)

// FetchServers 下載並解析 VPN Gate 公開清單。
func FetchServers(ctx context.Context) ([]Server, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; zcode2api)")
	var body []byte
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := httpClient.Do(req.Clone(ctx))
		if err != nil {
			lastErr = fmt.Errorf("下載 VPN Gate 清單失敗: %w", err)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("下載 VPN Gate 清單失敗: HTTP %d", resp.StatusCode)
			continue
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxListBytes))
		_ = resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("讀取 VPN Gate 清單失敗: %w", err)
			continue
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		return nil, lastErr
	}
	servers, err := parseList(body)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, errors.New("VPN Gate 清單為空")
	}
	return servers, nil
}

// parseList 解析 VPN Gate 的 CSV 清單；格式錯誤的行逐一略過。
// 欄位順序：#HostName,IP,Score,Ping,Speed,CountryLong,CountryShort,NumVpnSessions,
// Uptime,TotalUsers,TotalTraffic,LogType,Operator,Message,OpenVPN_ConfigData_Base64
func parseList(data []byte) ([]Server, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var out []Server
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			continue
		}
		if len(rec) < 15 {
			continue
		}
		first := strings.TrimSpace(rec[0])
		if first == "" || strings.HasPrefix(first, "*") || strings.HasPrefix(first, "#") {
			continue
		}
		cfg, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rec[14]))
		if err != nil || len(cfg) == 0 {
			continue
		}
		s := Server{
			HostName:      first,
			IP:            strings.TrimSpace(rec[1]),
			CountryLong:   strings.TrimSpace(rec[5]),
			CountryShort:  strings.ToUpper(strings.TrimSpace(rec[6])),
			OpenVPNConfig: cfg,
		}
		if s.IP == "" || len(s.CountryShort) != 2 {
			continue
		}
		s.Score, _ = strconv.Atoi(strings.TrimSpace(rec[2]))
		s.Ping, _ = strconv.Atoi(strings.TrimSpace(rec[3]))
		speed, _ := strconv.ParseInt(strings.TrimSpace(rec[4]), 10, 64)
		s.Speed = speed
		s.Sessions, _ = strconv.Atoi(strings.TrimSpace(rec[7]))
		if s.Ping <= 0 {
			// 未回報 ping 的節點排在最後，但仍可嘗試
			s.Ping = 9999
		}
		out = append(out, s)
	}
	return out, nil
}

// supportedCiphers / supportedAuth 對齊 third_party/minivpn 的支援範圍。
var supportedCiphers = map[string]bool{
	"AES-128-CBC": true, "AES-192-CBC": true, "AES-256-CBC": true,
	"AES-128-GCM": true, "AES-192-GCM": true, "AES-256-GCM": true,
}

var supportedAuth = map[string]bool{"SHA1": true, "SHA256": true, "SHA512": true}

// Compatible 回報該節點的 OpenVPN 設定是否為 minivpn 可處理的形態。
// 刻意排除 tls-auth / tls-crypt、需要帳密或壓縮的設定，避免握手階段才失敗。
func Compatible(s Server) bool {
	cfg := strings.ReplaceAll(string(s.OpenVPNConfig), "\r\n", "\n")
	inInline := false
	hasClient, protoOK, cipherOK, authOK := false, false, false, false
	for _, raw := range strings.Split(cfg, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "<") {
			inInline = true
			continue
		}
		if strings.HasPrefix(line, "</") {
			inInline = false
			continue
		}
		if inInline {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		key := strings.ToLower(fields[0])
		switch key {
		case "client", "tls-client":
			hasClient = true
		case "proto":
			if len(fields) > 1 {
				p := strings.ToLower(fields[1])
				protoOK = p == "tcp" || p == "tcp-client" || p == "udp"
			}
		case "cipher":
			if len(fields) > 1 {
				cipherOK = supportedCiphers[strings.ToUpper(fields[1])]
			}
		case "data-ciphers", "data-ciphers-fallback":
			for _, c := range fields[1:] {
				if supportedCiphers[strings.ToUpper(c)] {
					cipherOK = true
				}
			}
		case "auth":
			if len(fields) > 1 {
				authOK = supportedAuth[strings.ToUpper(fields[1])]
			}
		case "tls-auth", "tls-crypt", "tls-crypt-v2", "auth-user-pass", "static-challenge":
			return false
		case "comp-lzo":
			// 只接受「comp-lzo no」；其餘壓縮形態不支援
			if len(fields) > 1 && strings.EqualFold(fields[1], "no") {
				continue
			}
			return false
		}
	}
	return hasClient && protoOK && cipherOK && authOK
}

// Candidates 依國家 / 指定節點篩選可用節點並排序（延遲低、分數高優先）。
// offset 用於失敗後輪替：從第 offset 個開始取 limit 個。
func Candidates(list []Server, country, server string, offset, limit int) []Server {
	country = strings.ToUpper(strings.TrimSpace(country))
	server = strings.ToLower(strings.TrimSpace(server))
	filtered := make([]Server, 0, len(list))
	for _, s := range list {
		if !Compatible(s) {
			continue
		}
		if country != "" && s.CountryShort != country {
			continue
		}
		if server != "" && !strings.Contains(strings.ToLower(s.IP), server) && !strings.Contains(strings.ToLower(s.HostName), server) {
			continue
		}
		filtered = append(filtered, s)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].Ping != filtered[j].Ping {
			return filtered[i].Ping < filtered[j].Ping
		}
		return filtered[i].Score > filtered[j].Score
	})
	if len(filtered) == 0 {
		return nil
	}
	if limit <= 0 || limit > len(filtered) {
		limit = len(filtered)
	}
	out := make([]Server, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, filtered[(offset+i)%len(filtered)])
	}
	return out
}

// Country 是某個國家的可用節點摘要（供後台選擇）。
type Country struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	Servers    int    `json:"servers"`
	BestPingMs int    `json:"best_ping_ms"`
}

// Countries 統計清單中每個國家的相容節點數與最低延遲，依節點數排序。
func Countries(list []Server) []Country {
	byCode := map[string]*Country{}
	for _, s := range list {
		if !Compatible(s) {
			continue
		}
		c := byCode[s.CountryShort]
		if c == nil {
			c = &Country{Code: s.CountryShort, Name: s.CountryLong, BestPingMs: 9999}
			byCode[s.CountryShort] = c
		}
		c.Servers++
		if s.Ping < c.BestPingMs {
			c.BestPingMs = s.Ping
		}
	}
	out := make([]Country, 0, len(byCode))
	for _, c := range byCode {
		if c.BestPingMs == 9999 {
			c.BestPingMs = 0
		}
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Servers != out[j].Servers {
			return out[i].Servers > out[j].Servers
		}
		return out[i].Code < out[j].Code
	})
	return out
}
