package store

import (
	"testing"

	"zcode2api/internal/model"
)

func TestWarpProfileLifecycle(t *testing.T) {
	s := newTestStore(t)
	p, err := s.AddWarpProfile("warp-us", WarpConfig{
		Country:    "us",
		PrivateKey: "secret-key",
		IPv4:       "172.16.0.2",
	}, "127.0.0.1:39101", true)
	if err != nil {
		t.Fatalf("新增 WARP 出口失敗: %v", err)
	}
	if p.Kind != "warp" || p.URL != "socks5h://127.0.0.1:39101" || p.Warp == nil || p.Warp.Listen != "127.0.0.1:39101" {
		t.Fatalf("WARP 線路欄位不符: %+v", p)
	}
	if _, err := s.AddWarpProfile("warp-us", WarpConfig{}, "127.0.0.1:39102", true); err == nil {
		t.Fatal("重複名稱應被拒絕")
	}

	acc, err := s.AddAccount(model.ProviderZai, "a", "header.payload.sig")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AssignProxyProfile(acc.ID, p.ID); !ok || err != nil {
		t.Fatalf("指派 WARP 出口失敗: %v %v", ok, err)
	}
	got := s.Find(model.ProviderZai, acc.ID)
	if got.ProxyURL == nil || *got.ProxyURL != "socks5h://127.0.0.1:39101" {
		t.Fatalf("帳號應指向 WARP 本機 SOCKS: %v", got.ProxyURL)
	}

	updated, err := s.UpdateWarpProfile(p.ID, "warp-de", "de", HelperVPNGate, "2001:db8::1", false)
	if err != nil {
		t.Fatalf("更新 WARP 出口失敗: %v", err)
	}
	if updated.Name != "warp-de" || updated.Warp.Country != "de" || updated.Warp.HelperKind != HelperVPNGate || updated.Enabled {
		t.Fatalf("更新欄位不符: %+v", updated)
	}

	// 監聽埠變更需同步已指派帳號
	updated, err = s.UpdateWarpListen(p.ID, "127.0.0.1:39202")
	if err != nil {
		t.Fatalf("更新監聽埠失敗: %v", err)
	}
	if updated.URL != "socks5h://127.0.0.1:39202" || updated.Warp.Listen != "127.0.0.1:39202" {
		t.Fatalf("監聽埠更新不符: %+v", updated)
	}
	got = s.Find(model.ProviderZai, acc.ID)
	if got.ProxyURL == nil || *got.ProxyURL != "socks5h://127.0.0.1:39202" {
		t.Fatalf("帳號 ProxyURL 未同步新監聽埠: %v", got.ProxyURL)
	}

	if ok, err := s.DeleteProxyProfile(p.ID); !ok || err != nil {
		t.Fatalf("刪除 WARP 出口失敗: %v %v", ok, err)
	}
	got = s.Find(model.ProviderZai, acc.ID)
	if got.ProxyID != nil || got.ProxyURL != nil {
		t.Fatalf("刪除後帳號應恢復直連: %+v", got)
	}
}
