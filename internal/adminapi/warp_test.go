package adminapi

import (
	"testing"

	"zcode2api/internal/store"
)

func TestProxyViewRedactsWarpSecrets(t *testing.T) {
	h := &Handler{}
	p := store.ProxyProfile{
		ID:      "proxy-1",
		Name:    "warp-us",
		URL:     "socks5h://127.0.0.1:39101",
		Enabled: true,
		Kind:    "warp",
		Warp: &store.WarpConfig{
			Country:        "us",
			Helper:         "2001:db8::1",
			Listen:         "127.0.0.1:39101",
			PrivateKey:     "secret-key",
			AccessToken:    "secret-token",
			EndpointPubKey: "secret-pub",
			DeviceID:       "device-id",
			EndpointV4:     "162.159.198.2",
			EndpointV6:     "2606:4700:103::2",
			IPv4:           "172.16.0.2",
			IPv6:           "2606:4700:110::2",
		},
	}
	v := h.proxyView(p)
	if v.Warp == nil {
		t.Fatal("WARP 視圖不應為空")
	}
	if v.Warp.PrivateKey != "" || v.Warp.AccessToken != "" || v.Warp.EndpointPubKey != "" ||
		v.Warp.DeviceID != "" || v.Warp.EndpointV4 != "" || v.Warp.EndpointV6 != "" ||
		v.Warp.IPv4 != "" || v.Warp.IPv6 != "" {
		t.Fatalf("WARP 憑證欄位未遮蔽: %+v", v.Warp)
	}
	if v.Warp.Country != "us" || v.Warp.Helper != "2001:db8::1" || v.Warp.Listen != "127.0.0.1:39101" {
		t.Fatalf("非機密設定應保留: %+v", v.Warp)
	}
	if p.Warp.PrivateKey != "secret-key" {
		t.Fatal("遮蔽不應修改原始資料")
	}
}
