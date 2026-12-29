package warp

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/proxy"
)

// TestLiveWarp 只在設定 WARP_LIVE_TEST=1 時執行，會真的註冊 Cloudflare WARP
// 並建立隧道；WARP_LIVE_COUNTRY 可指定出口國家（us/de/fi/nl/gb/my）。
func TestLiveWarp(t *testing.T) {
	if os.Getenv("WARP_LIVE_TEST") != "1" {
		t.Skip("設定 WARP_LIVE_TEST=1 才執行真實 WARP 測試")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cfg, err := Register(ctx, "zcode2api-test")
	if err != nil {
		t.Fatalf("註冊 WARP 失敗: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	country := os.Getenv("WARP_LIVE_COUNTRY")
	helper := os.Getenv("WARP_LIVE_HELPER")
	tun := newTunnel(*cfg, country, helper, ln, nil)
	tun.start()
	defer tun.stop()

	readyCtx, readyCancel := context.WithTimeout(ctx, 45*time.Second)
	tunNet, err := tun.waitReady(readyCtx)
	readyCancel()
	if err != nil {
		st := tun.status()
		t.Fatalf("WARP 隧道未就緒: %v (state=%s err=%s)", err, st.State, st.LastError)
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, 20*time.Second)
	ip, loc, colo, err := traceViaTun(checkCtx, tunNet)
	checkCancel()
	if err != nil {
		t.Fatalf("trace 失敗: %v (state=%s err=%s)", err, tun.status().State, tun.status().LastError)
	}
	t.Logf("WARP trace: ip=%s loc=%s colo=%s", ip, loc, colo)
	if country != "" && !equalFold(loc, country) {
		t.Fatalf("出口國家不符: 期望 %s，實際 %s", country, loc)
	}

	// 經本機 SOCKS5 出口實際發起 HTTPS 請求（IP 與網域名稱各一）
	dialer, err := proxy.SOCKS5("tcp", tun.listener.Addr().String(), nil, proxy.Direct)
	if err != nil {
		t.Fatalf("建立 SOCKS 客戶端失敗: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{Dial: dialer.Dial},
		Timeout:   20 * time.Second,
	}
	for _, target := range []string{"https://1.1.1.1/cdn-cgi/trace", "https://www.cloudflare.com/cdn-cgi/trace"} {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatalf("經 WARP SOCKS 請求 %s 失敗: %v", target, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		t.Logf("經 WARP SOCKS 請求 %s 成功: %s", target, strings.ReplaceAll(strings.TrimSpace(string(body)), "\n", " "))
		if !strings.Contains(string(body), "warp=on") {
			t.Fatalf("SOCKS 出口未經 WARP: %s", body)
		}
	}
}

// TestLiveWarpMigrationRelay 用本機 UDP 中繼模擬可達的輔助端點，驗證
// 「先經輔助端點建立工作階段，再切換到官方端點」的遷移路徑。
func TestLiveWarpMigrationRelay(t *testing.T) {
	if os.Getenv("WARP_LIVE_TEST") != "1" {
		t.Skip("設定 WARP_LIVE_TEST=1 才執行真實 WARP 測試")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cfg, err := Register(ctx, "zcode2api-relay-test")
	if err != nil {
		t.Fatalf("註冊 WARP 失敗: %v", err)
	}
	official, err := resolveEndpoint(cfg.EndpointV4, DefaultEndpointV4)
	if err != nil {
		t.Fatal(err)
	}
	relay := startUDPRelay(t, official)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tun := newTunnel(*cfg, "", relay.LocalAddr().String(), ln, nil)
	tun.start()
	defer tun.stop()
	readyCtx, readyCancel := context.WithTimeout(ctx, 45*time.Second)
	tunNet, err := tun.waitReady(readyCtx)
	readyCancel()
	if err != nil {
		st := tun.status()
		t.Fatalf("遷移隧道未就緒: %v (state=%s err=%s)", err, st.State, st.LastError)
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, 20*time.Second)
	ip, loc, colo, err := traceViaTun(checkCtx, tunNet)
	checkCancel()
	if err != nil {
		t.Fatalf("遷移後 trace 失敗: %v", err)
	}
	t.Logf("migration trace: ip=%s loc=%s colo=%s", ip, loc, colo)
}

// startUDPRelay 在本機啟動一個簡單 UDP 中繼：每個用戶端位址對應一條到
// 目標端點的 UDP socket，雙向轉發封包。
func startUDPRelay(t *testing.T, target *net.UDPAddr) *net.UDPConn {
	t.Helper()
	ln, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	type peer struct {
		up *net.UDPConn
	}
	peers := make(map[string]*peer)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, from, err := ln.ReadFromUDP(buf)
			if err != nil {
				return
			}
			key := from.String()
			p := peers[key]
			if p == nil {
				up, err := net.DialUDP("udp4", nil, target)
				if err != nil {
					continue
				}
				p = &peer{up: up}
				peers[key] = p
				go func(client *net.UDPAddr, up *net.UDPConn) {
					b := make([]byte, 64<<10)
					for {
						n, err := up.Read(b)
						if err != nil {
							return
						}
						if _, err := ln.WriteToUDP(b[:n], client); err != nil {
							return
						}
					}
				}(from, up)
			}
			_, _ = p.up.Write(buf[:n])
		}
	}()
	return ln
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'a' <= ca && ca <= 'z' {
			ca -= 'a' - 'A'
		}
		if 'a' <= cb && cb <= 'z' {
			cb -= 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
