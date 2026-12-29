// Package cftrace 經由指定的使用者態網路堆疊查詢 Cloudflare trace，
// 取得該出口的公網 IP、國家代碼與 colo。WARP 與 VPN Gate 共用。
package cftrace

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"
)

// Result 是一次 Cloudflare trace 的重點欄位。
type Result struct {
	IP   string
	Loc  string
	Colo string
}

// ViaNet 經 tunNet 連到 1.1.1.1:443 查詢 /cdn-cgi/trace。
// 直接以 IP 連線，避免出口核對受 DNS 解析影響（同 usque-app 的做法）。
func ViaNet(ctx context.Context, tunNet *netstack.Net) (Result, error) {
	if tunNet == nil {
		return Result{}, errors.New("網路堆疊尚未就緒")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, err := tunNet.DialContext(dialCtx, "tcp", "1.1.1.1:443")
	if err != nil {
		return Result{}, fmt.Errorf("連線 Cloudflare trace 失敗: %w", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(12 * time.Second))
	tlsConn := tls.Client(conn, &tls.Config{ServerName: "1.1.1.1", MinVersion: tls.VersionTLS12})
	if err := tlsConn.HandshakeContext(dialCtx); err != nil {
		return Result{}, fmt.Errorf("Cloudflare trace TLS 失敗: %w", err)
	}
	req := "GET /cdn-cgi/trace HTTP/1.1\r\nHost: 1.1.1.1\r\nUser-Agent: zcode2api\r\nConnection: close\r\n\r\n"
	if _, err := io.WriteString(tlsConn, req); err != nil {
		return Result{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(tlsConn, 32<<10))
	if err != nil && len(raw) == 0 {
		return Result{}, err
	}
	res := parseTrace(string(raw))
	if res.Loc == "" {
		return Result{}, errors.New("Cloudflare trace 未回傳出口國家")
	}
	return res, nil
}

// parseTrace 解析純文字或 HTTP（含 chunked）回應中的 trace 欄位。
func parseTrace(text string) Result {
	var res Result
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		// chunked 編碼的區塊大小行（純十六進位）直接略過
		if line == "" || !strings.Contains(line, "=") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "ip":
			res.IP = strings.TrimSpace(v)
		case "loc":
			res.Loc = strings.TrimSpace(v)
		case "colo":
			res.Colo = strings.TrimSpace(v)
		}
	}
	return res
}

// ParseTrace 匯出解析函式供測試與其他套件使用。
func ParseTrace(text string) Result { return parseTrace(text) }
