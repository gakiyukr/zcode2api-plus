package warp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"zcode2api/internal/store"
	"zcode2api/internal/web"
)

// ErrInvalidConfig 表示 WARP 出口設定不合法（例如不支援的國家）。
var ErrInvalidConfig = errors.New("WARP 設定無效")

// Manager 管理所有 WARP 出口實例的生命週期。
type Manager struct {
	st *store.Store

	// HelperFactory 提供「VPN Gate 前置通道」；由 main 注入 vpngate 管理器。
	// 為 nil 時，HelperKind=vpngate 的設定會被拒絕。
	HelperFactory HelperFactory

	mu      sync.Mutex
	tunnels map[string]*Tunnel
}

// NewManager 建立 WARP 管理器。
func NewManager(st *store.Store) *Manager {
	return &Manager{st: st, tunnels: make(map[string]*Tunnel)}
}

// StartAll 啟動所有已設定的 WARP 出口（服務啟動時呼叫）。
func (m *Manager) StartAll() {
	for _, p := range m.st.ListProxyProfiles() {
		if p.Kind != "warp" || p.Warp == nil {
			continue
		}
		if err := m.startTunnel(p); err != nil {
			web.Warn("warp", fmt.Sprintf("啟動 WARP 出口 %s 失敗: %v", p.Name, err))
		}
	}
}

// Close 停止所有 WARP 出口（服務關閉時呼叫）。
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

// Create 註冊一個新的免費 WARP 帳號並建立可用的出口線路。
// helperKind 為 builtin / custom / vpngate（僅指定國家時有意義）。
func (m *Manager) Create(ctx context.Context, name, country, helperKind, helper string) (store.ProxyProfile, error) {
	country = strings.ToLower(strings.TrimSpace(country))
	helperKind = normalizeHelperKind(helperKind, helper)
	helper = strings.TrimSpace(helper)
	if err := validateExit(m.HelperFactory != nil, country, helperKind, helper); err != nil {
		return store.ProxyProfile{}, err
	}
	cfg, err := Register(ctx, "zcode2api")
	if err != nil {
		return store.ProxyProfile{}, err
	}
	listen, err := allocateListen()
	if err != nil {
		return store.ProxyProfile{}, fmt.Errorf("配置 WARP 本機監聽埠失敗: %w", err)
	}
	profile, err := m.st.AddWarpProfile(name, store.WarpConfig{
		Country:        country,
		HelperKind:     helperKind,
		Helper:         helper,
		PrivateKey:     cfg.PrivateKey,
		EndpointV4:     cfg.EndpointV4,
		EndpointV6:     cfg.EndpointV6,
		EndpointPubKey: cfg.EndpointPubKey,
		DeviceID:       cfg.DeviceID,
		AccessToken:    cfg.AccessToken,
		IPv4:           cfg.IPv4,
		IPv6:           cfg.IPv6,
	}, listen, true)
	if err != nil {
		return store.ProxyProfile{}, err
	}
	if err := m.startTunnel(profile); err != nil {
		// 建立失敗不留下壞線路
		_, _ = m.st.DeleteProxyProfile(profile.ID)
		return store.ProxyProfile{}, err
	}
	web.Ok("warp", fmt.Sprintf("WARP 出口 %s 已建立（國家 %s，監聽 %s）", profile.Name, displayCountry(country), listen))
	return profile, nil
}

// Update 更新 WARP 出口；出口國家或前置通道變更時重建隧道。
func (m *Manager) Update(profileID, name, country, helperKind, helper string, enabled bool) (store.ProxyProfile, error) {
	country = strings.ToLower(strings.TrimSpace(country))
	helperKind = normalizeHelperKind(helperKind, helper)
	helper = strings.TrimSpace(helper)
	if err := validateExit(m.HelperFactory != nil, country, helperKind, helper); err != nil {
		return store.ProxyProfile{}, err
	}
	existing := m.findProfile(profileID)
	if existing == nil || existing.Kind != "warp" || existing.Warp == nil {
		return store.ProxyProfile{}, store.ErrNotFound
	}
	changed := existing.Warp.Country != country ||
		existing.Warp.HelperKind != helperKind ||
		strings.TrimSpace(existing.Warp.Helper) != helper
	if changed {
		m.stopTunnel(profileID)
	}
	profile, err := m.st.UpdateWarpProfile(profileID, name, country, helperKind, helper, enabled)
	if err != nil {
		if changed {
			// 更新失敗時嘗試以舊設定恢復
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

// Delete 停止隧道並刪除 WARP 出口（已指派帳號由 Store 自動改回直連）。
func (m *Manager) Delete(profileID string) (bool, error) {
	m.stopTunnel(profileID)
	return m.st.DeleteProxyProfile(profileID)
}

// Status 回傳指定出口的執行期狀態。
func (m *Manager) Status(profileID string) Status {
	m.mu.Lock()
	t := m.tunnels[profileID]
	m.mu.Unlock()
	if t == nil {
		return Status{State: "stopped"}
	}
	return t.status()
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
	if profile.Kind != "warp" || profile.Warp == nil {
		return errors.New("不是 WARP 出口")
	}
	// 先確保本機監聽埠可用；若被佔用就重新分配並同步已指派帳號。
	listen := strings.TrimSpace(profile.Warp.Listen)
	var ln net.Listener
	var err error
	if listen != "" {
		ln, err = net.Listen("tcp", listen)
	}
	if err != nil || ln == nil {
		newListen, allocErr := allocateListen()
		if allocErr != nil {
			return fmt.Errorf("配置 WARP 本機監聽埠失敗: %w", allocErr)
		}
		updated, updateErr := m.st.UpdateWarpListen(profile.ID, newListen)
		if updateErr != nil {
			return updateErr
		}
		profile = updated
		listen = newListen
		ln, err = net.Listen("tcp", listen)
		if err != nil {
			return fmt.Errorf("綁定 WARP 本機監聽 %s 失敗: %w", listen, err)
		}
	}
	cfg := Config{
		PrivateKey:     profile.Warp.PrivateKey,
		EndpointV4:     profile.Warp.EndpointV4,
		EndpointV6:     profile.Warp.EndpointV6,
		EndpointPubKey: profile.Warp.EndpointPubKey,
		DeviceID:       profile.Warp.DeviceID,
		AccessToken:    profile.Warp.AccessToken,
		IPv4:           profile.Warp.IPv4,
		IPv6:           profile.Warp.IPv6,
	}
	kind := normalizeHelperKind(profile.Warp.HelperKind, profile.Warp.Helper)
	var factory HelperFactory
	if kind == store.HelperVPNGate {
		if m.HelperFactory == nil {
			_ = ln.Close()
			return fmt.Errorf("%w: VPN Gate 前置通道未啟用", ErrInvalidConfig)
		}
		factory = m.HelperFactory
	}
	t := newTunnel(cfg, profile.Warp.Country, profile.Warp.Helper, ln, factory)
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

// normalizeHelperKind 把空白 / 舊值的來源代碼正規化：
// 有自訂 Helper 位址但未指定來源時視為 custom，否則為 builtin。
func normalizeHelperKind(kind, helper string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case store.HelperCustom:
		return store.HelperCustom
	case store.HelperVPNGate:
		return store.HelperVPNGate
	}
	if strings.TrimSpace(helper) != "" {
		return store.HelperCustom
	}
	return store.HelperBuiltin
}

func validateExit(hasHelperFactory bool, country, helperKind, helper string) error {
	if country == "" {
		if helper != "" {
			return fmt.Errorf("%w: 自訂輔助端點必須同時指定出口國家", ErrInvalidConfig)
		}
		return nil
	}
	switch helperKind {
	case store.HelperCustom:
		return nil
	case store.HelperVPNGate:
		if !hasHelperFactory {
			return fmt.Errorf("%w: VPN Gate 前置通道未啟用", ErrInvalidConfig)
		}
		return nil
	}
	if helper != "" {
		return nil
	}
	if _, ok := countryPresets[country]; !ok {
		return fmt.Errorf("%w: 不支援的國家 %q（內建支援 %s，或改用 VPN Gate / 自訂輔助端點）",
			ErrInvalidConfig, country, strings.Join(CountryCodes(), "/"))
	}
	return nil
}

func displayCountry(country string) string {
	if country == "" {
		return "預設"
	}
	return strings.ToUpper(country)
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

// ProbeExit 透過既有 SOCKS 出口查詢 Cloudflare trace，供測試/診斷使用。
func (m *Manager) ProbeExit(ctx context.Context, profileID string) (string, string, error) {
	m.mu.Lock()
	t := m.tunnels[profileID]
	m.mu.Unlock()
	if t == nil {
		return "", "", errors.New("WARP 出口未啟動")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tunNet, err := t.waitReady(dialCtx)
	if err != nil {
		return "", "", err
	}
	ip, loc, _, err := traceViaTun(dialCtx, tunNet)
	if err != nil {
		return "", "", err
	}
	return ip, loc, nil
}
