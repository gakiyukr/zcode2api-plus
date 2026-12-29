package warp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"zcode2api/internal/store"
)

func TestRegisterFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/reg":
			var req map[string]any
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("註冊請求不是 JSON: %v", err)
			}
			if req["model"] != "PC" || req["key_type"] != "curve25519" || req["locale"] != "en_US" {
				t.Errorf("註冊請求欄位不符: %v", req)
			}
			if r.Header.Get("CF-Client-Version") == "" || r.Header.Get("User-Agent") == "" {
				t.Errorf("缺少 Cloudflare 客戶端標頭")
			}
			_, _ = w.Write([]byte(`{"id":"dev-1","token":"tok-1","config":{"peers":[],"interface":{"addresses":{}}}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/reg/dev-1":
			if r.Header.Get("Authorization") != "Bearer tok-1" {
				t.Errorf("入網請求缺少 Bearer token: %q", r.Header.Get("Authorization"))
			}
			var req map[string]any
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("入網請求不是 JSON: %v", err)
			}
			if req["key_type"] != "masque" || req["tunnel_type"] != "masque" || req["key"] == "" {
				t.Errorf("入網請求欄位不符: %v", req)
			}
			_, _ = w.Write([]byte(`{
				"id":"dev-1",
				"config":{
					"peers":[{"public_key":"-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----","endpoint":{"v4":"162.159.198.2:0","v6":"[2606:4700:103::2]:0"}}],
					"interface":{"addresses":{"v4":"172.16.0.2","v6":"2606:4700:110:8a36::2"}}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldBase := apiBase
	apiBase = srv.URL
	t.Cleanup(func() { apiBase = oldBase })

	cfg, err := Register(context.Background(), "unit-test")
	if err != nil {
		t.Fatalf("Register 失敗: %v", err)
	}
	if cfg.DeviceID != "dev-1" || cfg.AccessToken != "tok-1" {
		t.Fatalf("裝置憑證不符: %+v", cfg)
	}
	if cfg.EndpointV4 != "162.159.198.2" || cfg.EndpointV6 != "2606:4700:103::2" {
		t.Fatalf("端點清理不符: v4=%q v6=%q", cfg.EndpointV4, cfg.EndpointV6)
	}
	if cfg.IPv4 != "172.16.0.2" || cfg.IPv6 != "2606:4700:110:8a36::2" {
		t.Fatalf("隧道位址不符: %q %q", cfg.IPv4, cfg.IPv6)
	}
	if cfg.PrivateKey == "" || !strings.Contains(cfg.EndpointPubKey, "BEGIN PUBLIC KEY") {
		t.Fatalf("缺少金鑰資訊")
	}
}

func TestValidateExit(t *testing.T) {
	if err := validateExit(false, "", store.HelperBuiltin, ""); err != nil {
		t.Fatalf("預設出口應允許: %v", err)
	}
	if err := validateExit(false, "us", store.HelperBuiltin, ""); err != nil {
		t.Fatalf("內建國家應允許: %v", err)
	}
	if err := validateExit(false, "jp", store.HelperBuiltin, ""); err == nil {
		t.Fatal("無內建輔助端點的國家應拒絕")
	}
	if err := validateExit(false, "jp", store.HelperVPNGate, ""); err == nil {
		t.Fatal("VPN Gate 前置通道未啟用時應拒絕")
	}
	if err := validateExit(true, "jp", store.HelperVPNGate, ""); err != nil {
		t.Fatalf("VPN Gate 前置通道啟用後應允許任意國家: %v", err)
	}
	if err := validateExit(false, "jp", store.HelperCustom, "2001:db8::1"); err != nil {
		t.Fatalf("自訂輔助端點應允許任意國家: %v", err)
	}
	if err := validateExit(false, "", store.HelperCustom, "2001:db8::1"); err == nil {
		t.Fatal("自訂輔助端點必須同時指定國家")
	}
}
