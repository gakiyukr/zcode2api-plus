package vpngate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"zcode2api/internal/store"
	"zcode2api/internal/web"
)

// Manager 管理 VPN Gate 出口（直接出口）與 WARP 前置通道的生命週期。
type Manager struct {
	st *store.Store

	mu      sync.Mutex
	list    []Server
	listAt  time.Time
	tunnels map[string]*Tunnel
}

// NewManager 建立 VPN Gate 管理器。
func NewManager(st *store.Store) *Manager {
	return &Manager{st: st, tunnels: make(map[string]*Tunnel)}
}

// Close 停止所有 VPN Gate 隧道。
func (m *Manager) Close() {
	m.mu.Lock()
	tunnels := make([]*Tunnel, 0, len(m.tunnels))
	for id, t := range m.tunnels {
		tunnels = append(tunnels, t)
		delete(m.tunnels, id)
	}
	m.mu.Unlock()
	for _, t := range tunnels {
		t.stop()
	}
}

// List 回傳快取的清單（1 小時有效），過期時重新下載。
func (m *Manager) List(ctx context.Context, force bool) ([]Server, error) {
	m.mu.Lock()
	if !force && len(m.list) > 0 && time.Since(m.listAt) < time.Hour {
		list := m.list
		m.mu.Unlock()
		return list, nil
	}
	m.mu.Unlock()
	list, err := FetchServers(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.list, m.listAt = list, time.Now()
	m.mu.Unlock()
	return list, nil
}

// Countries 回傳目前清單中各國家的相容節點統計。
func (m *Manager) Countries(ctx context.Context) ([]Country, error) {
	list, err := m.List(ctx, false)
	if err != nil {
		return nil, err
	}
	return Countries(list), nil
}

// StartAll 啟動所有已設定的 VPN Gate 出口（服務啟動時呼叫）。
func (m *Manager) StartAll() {
	for _, p := range m.st.ListProxyProfiles() {
		if p.Kind != "vpngate" || p.VPNGate == nil {
			continue
		}
		if err := m.startTunnel(p); err != nil {
			web.Warn("vpngate", fmt.Sprintf("啟動 VPN Gate 出口 %s 失敗: %v", p.Name, err))
		}
	}
}

// Create 下載清單並建立一條 VPN Gate 直接出口線路。
func (m *Manager) Create(ctx context.Context, name, country, server string) (store.ProxyProfile, error) {
	list, err := m.List(ctx, false)
	if err != nil {
		return store.ProxyProfile{}, err
	}
	if len(Candidates(list, country, server, 0, 1)) == 0 {
		return store.ProxyProfile{}, fmt.Errorf("%w: 找不到相容的 VPN Gate 節點（國家=%s，節點=%s）",
			ErrInvalidConfig, display(country), display(server))
	}
	listen, err := allocateListen()
	if err != nil {
		return store.ProxyProfile{}, fmt.Errorf("配置本機監聽埠失敗: %w", err)
	}
	profile, err := m.st.AddVPNGateProfile(name, store.VPNGateConfig{
		Country: country,
		Server:  server,
	}, listen, true)
	if err != nil {
		return store.ProxyProfile{}, err
	}
	if err := m.startTunnel(profile); err != nil {
		_, _ = m.st.DeleteProxyProfile(profile.ID)
		return store.ProxyProfile{}, err
	}
	web.Ok("vpngate", fmt.Sprintf("VPN Gate 出口 %s 已建立（國家 %s，監聽 %s）", profile.Name, display(country), listen))
	return profile, nil
}

// Update 更新 VPN Gate 出口；國家或節點變更時重建隧道。
func (m *Manager) Update(profileID, name, country, server string, enabled bool) (store.ProxyProfile, error) {
	existing := m.findProfile(profileID)
	if existing == nil || existing.Kind != "vpngate" || existing.VPNGate == nil {
		return store.ProxyProfile{}, store.ErrNotFound
	}
	changed := !strings.EqualFold(existing.VPNGate.Country, country) || existing.VPNGate.Server != server
	if changed {
		m.stopTunnel(profileID)
	}
	profile, err := m.st.UpdateVPNGateProfile(profileID, name, country, server, enabled)
	if err != nil {
		if changed {
			_ = m.startTunnel(*existing)
		}
		return store.ProxyProfile{}, err
	}
	if changed {
		if err := m.startTunnel(profile); err != nil {
			return store.ProxyProfile{}, err
		}
	}
	return profile, nil
}

// Delete 停止隧道並刪除出口；已指派帳號由 Store 自動改回直連。
func (m *Manager) Delete(profileID string) (bool, error) {
	m.stopTunnel(profileID)
	return m.st.DeleteProxyProfile(profileID)
}

// Status 回傳隧道執行期狀態。
func (m *Manager) Status(profileID string) Status {
	m.mu.Lock()
	t := m.tunnels[profileID]
	m.mu.Unlock()
	if t == nil {
		return Status{State: "stopped"}
	}
	return t.status()
}

// ExitProbe 回傳目前實測出口 IP 與國家。
func (m *Manager) ExitProbe(profileID string) (string, string, error) {
	st := m.Status(profileID)
	if st.ExitIP == "" {
		return "", "", errors.New("VPN Gate 出口尚未量測完成")
	}
	return st.ExitIP, st.ExitCountry, nil
}

// HelperFactory 實作 warp.HelperFactory，供 WARP 的「VPN Gate 前置通道」模式使用：
// 在目標國家拉起一條短暫的 VPN Gate OpenVPN 隧道，於本機起一個 UDP 中繼，
// 把目的地 official（WARP 官方端點）的 UDP 封包送進該隧道。
// 中繼 continuations 由 cleanup 關閉；呼叫方必須在 WARP 路徑遷移完成後呼叫 cleanup。
func (m *Manager) HelperFactory(ctx context.Context, country, helper, official string) (string, func(), error) {
	if country == "" {
		return "", nil, errors.New("VPN Gate 前置通道需要指定出口國家")
	}
	list, err := m.List(ctx, false)
	if err != nil {
		return "", nil, err
	}
	cands := Candidates(list, country, helper, 0, 8)
	if len(cands) == 0 {
		return "", nil, fmt.Errorf("VPN Gate 在 %s 沒有相容節點", display(country))
	}
	target, err := net.ResolveUDPAddr("udp", official)
	if err != nil {
		return "", nil, fmt.Errorf("WARP 官方端點 %q 無效: %w", official, err)
	}
	// 建立一條短暫的 VPN Gate OpenVPN 隧道，等其 netstack 就緒。
	tun := newTunnel(country, helper, list, mustLocalListener())
	tun.start()
	readyCtx, readyCancel := context.WithTimeout(ctx, 90*time.Second)
	tunNet, tunErr := tun.WaitNet(readyCtx)
	readyCancel()
	if tunErr != nil {
		tun.stop()
		return "", nil, tunErr
	}
	// UDP 中繼：WARP 送來的 UDP 封包经 tunNet 轉發到 target（WARP 官方端點），
	// 回程封包回到 WARP 的 UDP 來源，使 QUIC 握手看起來是從該國 VPN Gate 出口發出。
	relay, cleanupRelay, err := startNetstackRelay(tunNet, target)
	if err != nil {
		tun.stop()
		return "", nil, err
	}
	cleanup := func() {
		cleanupRelay()
		tun.stop()
	}
	return relay, cleanup, nil
}

// startNetstackRelay 啟動本機 UDP 中繼：每個來源 socket 對應一條經 tunNet 到 target 的
// UDP 連線（也就是流量的實際出口是 VPN Gate 節點），雙向轉發封包。
func startNetstackRelay(tunNet *netstack.Net, target *net.UDPAddr) (string, func(), error) {
	ln, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return "", nil, err
	}
	var peersMu sync.Mutex
	peers := make(map[string]net.Conn)
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, from, err := ln.ReadFromUDP(buf)
			if err != nil {
				return
			}
			key := from.String()
			peersMu.Lock()
			up := peers[key]
			if up == nil {
				up, err = tunNet.DialContext(context.Background(), "udp", target.String())
				if err == nil {
					peers[key] = up
					go func(client *net.UDPAddr, up net.Conn) {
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
			}
			peersMu.Unlock()
			if err == nil {
				_, _ = up.Write(buf[:n])
			}
		}
	}()
	cleanup := func() {
		select {
		case <-done:
		default:
			close(done)
		}
		_ = ln.Close()
		peersMu.Lock()
		for _, up := range peers {
			_ = up.Close()
		}
		peers = nil
		peersMu.Unlock()
	}
	return ln.LocalAddr().String(), cleanup, nil
}

func (m *Manager) findProfile(profileID string) *store.ProxyProfile {
	for _, p := range m.st.ListProxyProfiles() {
		if p.ID == profileID {
			cp := p
			return &cp
		}
	}
	return nil
}

func (m *Manager) stopTunnel(profileID string) {
	m.mu.Lock()
	t := m.tunnels[profileID]
	delete(m.tunnels, profileID)
	m.mu.Unlock()
	if t != nil {
		t.stop()
	}
}

func (m *Manager) startTunnel(profile store.ProxyProfile) error {
	if profile.Kind != "vpngate" || profile.VPNGate == nil {
		return errors.New("不是 VPN Gate 出口")
	}
	listen := strings.TrimSpace(profile.VPNGate.Listen)
	var ln net.Listener
	var err error
	if listen != "" {
		ln, err = net.Listen("tcp", listen)
	}
	if err != nil || ln == nil {
		newListen, allocErr := allocateListen()
		if allocErr != nil {
			return fmt.Errorf("配置本機監聽埠失敗: %w", allocErr)
		}
		updated, updateErr := m.st.UpdateVPNGateListen(profile.ID, newListen)
		if updateErr != nil {
			return updateErr
		}
		profile = updated
		listen = newListen
		ln, err = net.Listen("tcp", listen)
		if err != nil {
			return fmt.Errorf("綁定本機監聽 %s 失敗: %w", listen, err)
		}
	}
	list, err := m.List(context.Background(), false)
	if err != nil {
		_ = ln.Close()
		return err
	}
	t := newTunnel(profile.VPNGate.Country, profile.VPNGate.Server, list, ln)
	m.mu.Lock()
	if old := m.tunnels[profile.ID]; old != nil {
		m.mu.Unlock()
		old.stop()
		m.mu.Lock()
	}
	m.tunnels[profile.ID] = t
	m.mu.Unlock()
	t.start()
	return nil
}

func allocateListen() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func mustLocalListener() net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	return ln
}
