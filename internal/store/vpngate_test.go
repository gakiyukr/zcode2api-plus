package store

import (
	"testing"

	"zcode2api/internal/model"
)

func TestVPNGateProfileLifecycle(t *testing.T) {
	s := newTestStore(t)
	p, err := s.AddVPNGateProfile("vg-jp", VPNGateConfig{Country: "jp", Server: "219.100.37.212"}, "127.0.0.1:39301", true)
	if err != nil {
		t.Fatalf("新增 VPN Gate 出口失敗: %v", err)
	}
	if p.Kind != "vpngate" || p.URL != "socks5h://127.0.0.1:39301" || p.VPNGate == nil || p.VPNGate.Country != "JP" {
		t.Fatalf("VPN Gate 線路欄位不符: %+v", p)
	}
	if _, err := s.AddVPNGateProfile("vg-jp", VPNGateConfig{}, "127.0.0.1:39302", true); err == nil {
		t.Fatal("重複名稱應被拒絕")
	}

	acc, err := s.AddAccount(model.ProviderZai, "a", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AssignProxyProfile(acc.ID, p.ID); !ok || err != nil {
		t.Fatalf("指派 VPN Gate 出口失敗: %v %v", ok, err)
	}
	got := s.Find(model.ProviderZai, acc.ID)
	if got.ProxyURL == nil || *got.ProxyURL != "socks5h://127.0.0.1:39301" {
		t.Fatalf("帳號應指向 VPN Gate 本機 SOCKS: %v", got.ProxyURL)
	}

	updated, err := s.UpdateVPNGateProfile(p.ID, "vg-kr", "kr", "", false)
	if err != nil {
		t.Fatalf("更新 VPN Gate 出口失敗: %v", err)
	}
	if updated.Name != "vg-kr" || updated.VPNGate.Country != "KR" || updated.VPNGate.Server != "" || updated.Enabled {
		t.Fatalf("更新欄位不符: %+v", updated)
	}

	updated, err = s.UpdateVPNGateListen(p.ID, "127.0.0.1:39402")
	if err != nil {
		t.Fatalf("更新監聽埠失敗: %v", err)
	}
	if updated.URL != "socks5h://127.0.0.1:39402" || updated.VPNGate.Listen != "127.0.0.1:39402" {
		t.Fatalf("監聽埠更新不符: %+v", updated)
	}
	got = s.Find(model.ProviderZai, acc.ID)
	if got.ProxyURL == nil || *got.ProxyURL != "socks5h://127.0.0.1:39402" {
		t.Fatalf("帳號 ProxyURL 未同步新監聽埠: %v", got.ProxyURL)
	}

	if ok, err := s.DeleteProxyProfile(p.ID); !ok || err != nil {
		t.Fatalf("刪除 VPN Gate 出口失敗: %v %v", ok, err)
	}
	got = s.Find(model.ProviderZai, acc.ID)
	if got.ProxyID != nil || got.ProxyURL != nil {
		t.Fatalf("刪除後帳號應恢復直連: %+v", got)
	}
}
