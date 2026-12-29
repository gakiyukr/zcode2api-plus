// Package warp 提供內建的 Cloudflare WARP（MASQUE）出口：註冊免費 WARP 帳號、
// 建立 Connect-IP 隧道、以本機 SOCKS5 代理提供給帳號池使用。
//
// 註冊與 MASQUE 握手流程移植自 Diniboy1123/usque（MIT License），
// 出口國家選擇參考 GeorgeXie2333/usque-app 的 WARP exit region 設計。
package warp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultEndpointV4 / DefaultEndpointV6 是官方 WARP MASQUE 入口。
	DefaultEndpointV4 = "162.159.198.2"
	DefaultEndpointV6 = "2606:4700:103::2"
	// DefaultPort / DefaultSNI / ConnectURI 對齊官方 WARP 客戶端。
	DefaultPort = 443
	DefaultSNI  = "consumer-masque.cloudflareclient.com"
	ConnectURI  = "https://cloudflareaccess.com"
)

// apiBase 可在測試中替換為 httptest 位址。
var apiBase = "https://api.cloudflareclient.com/v0a4471"

var apiClient = &http.Client{Timeout: 30 * time.Second}

// Config 是一組 WARP 裝置憑證與端點設定（與 usque 的 config.json 相容）。
type Config struct {
	PrivateKey     string `json:"private_key"`
	EndpointV4     string `json:"endpoint_v4"`
	EndpointV6     string `json:"endpoint_v6"`
	EndpointPubKey string `json:"endpoint_pub_key"`
	DeviceID       string `json:"id"`
	AccessToken    string `json:"access_token"`
	IPv4           string `json:"ipv4"`
	IPv6           string `json:"ipv6"`
}

// APIError 是 Cloudflare API 的錯誤信封。
type APIError struct {
	Status  int
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

func (e *APIError) Error() string {
	if len(e.Errors) == 0 {
		return fmt.Sprintf("Cloudflare API 錯誤（HTTP %d）", e.Status)
	}
	msgs := make([]string, 0, len(e.Errors))
	for _, item := range e.Errors {
		if item.Message != "" {
			msgs = append(msgs, item.Message)
		} else {
			msgs = append(msgs, fmt.Sprintf("code %d", item.Code))
		}
	}
	return strings.Join(msgs, "; ")
}

type registration struct {
	Key       string `json:"key"`
	InstallID string `json:"install_id"`
	FcmToken  string `json:"fcm_token"`
	Tos       string `json:"tos"`
	Model     string `json:"model"`
	Serial    string `json:"serial_number"`
	OsVersion string `json:"os_version"`
	KeyType   string `json:"key_type"`
	TunType   string `json:"tunnel_type"`
	Locale    string `json:"locale"`
}

type deviceUpdate struct {
	Key     string `json:"key"`
	KeyType string `json:"key_type"`
	TunType string `json:"tunnel_type"`
	Name    string `json:"name,omitempty"`
}

type accountData struct {
	ID     string `json:"id"`
	Token  string `json:"token"`
	Config struct {
		Peers []struct {
			PublicKey string `json:"public_key"`
			Endpoint  struct {
				V4 string `json:"v4"`
				V6 string `json:"v6"`
			} `json:"endpoint"`
		} `json:"peers"`
		Interface struct {
			Addresses struct {
				V4 string `json:"v4"`
				V6 string `json:"v6"`
			} `json:"addresses"`
		} `json:"interface"`
	} `json:"config"`
}

// Register 註冊一個新的免費 WARP 帳號並以 MASQUE 公鑰入網。
// deviceName 可為空；locale 預設 en_US。
func Register(ctx context.Context, deviceName string) (*Config, error) {
	wgKey, err := randomBase64(32)
	if err != nil {
		return nil, fmt.Errorf("生成裝置金鑰失敗: %w", err)
	}
	serial, err := randomHex(8)
	if err != nil {
		return nil, fmt.Errorf("生成裝置序號失敗: %w", err)
	}
	payload := registration{
		Key:     wgKey,
		Tos:     time.Now().Format("2006-01-02T15:04:05.000-07:00"),
		Model:   "PC",
		Serial:  serial,
		KeyType: "curve25519",
		TunType: "wireguard",
		Locale:  "en_US",
	}
	var created accountData
	if err := apiCall(ctx, http.MethodPost, apiBase+"/reg", "", payload, &created); err != nil {
		return nil, fmt.Errorf("註冊 WARP 失敗: %w", err)
	}
	if strings.TrimSpace(created.ID) == "" || strings.TrimSpace(created.Token) == "" {
		return nil, errors.New("註冊 WARP 失敗: 回應缺少裝置 ID 或 Token")
	}

	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成 MASQUE 金鑰失敗: %w", err)
	}
	privDER, err := x509.MarshalECPrivateKey(privKey)
	if err != nil {
		return nil, fmt.Errorf("編碼 MASQUE 私鑰失敗: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("編碼 MASQUE 公鑰失敗: %w", err)
	}
	if deviceName = strings.TrimSpace(deviceName); deviceName == "" {
		deviceName = "zcode2api"
	}
	update := deviceUpdate{
		Key:     base64.StdEncoding.EncodeToString(pubDER),
		KeyType: "masque",
		TunType: "masque",
		Name:    deviceName,
	}
	var enrolled accountData
	if err := apiCall(ctx, http.MethodPatch, apiBase+"/reg/"+created.ID, created.Token, update, &enrolled); err != nil {
		return nil, fmt.Errorf("WARP MASQUE 入網失敗: %w", err)
	}
	if len(enrolled.Config.Peers) == 0 {
		return nil, errors.New("WARP 入網失敗: 回應缺少對等節點資訊")
	}
	peer := enrolled.Config.Peers[0]
	deviceID := enrolled.ID
	if deviceID == "" {
		deviceID = created.ID
	}
	cfg := &Config{
		PrivateKey:     base64.StdEncoding.EncodeToString(privDER),
		EndpointV4:     cleanEndpoint(peer.Endpoint.V4, DefaultEndpointV4),
		EndpointV6:     cleanEndpoint(peer.Endpoint.V6, DefaultEndpointV6),
		EndpointPubKey: peer.PublicKey,
		DeviceID:       deviceID,
		AccessToken:    created.Token,
		IPv4:           strings.TrimSpace(enrolled.Config.Interface.Addresses.V4),
		IPv6:           strings.TrimSpace(enrolled.Config.Interface.Addresses.V6),
	}
	return cfg, nil
}

func apiCall(ctx context.Context, method, url, token string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "WARP for Android")
	req.Header.Set("CF-Client-Version", "a-6.35-4471")
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("Connection", "Keep-Alive")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{Status: resp.StatusCode}
		if json.Unmarshal(raw, apiErr) == nil && len(apiErr.Errors) > 0 {
			return apiErr
		}
		return fmt.Errorf("Cloudflare API 回應 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("解析 Cloudflare API 回應失敗: %w", err)
		}
	}
	return nil
}

func cleanEndpoint(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		host = strings.TrimSpace(host)
		if host != "" {
			return host
		}
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if i := strings.LastIndex(s, ":"); i >= 0 && !strings.Contains(s[:i], ":") {
		// IPv4:port 形式
		if net.ParseIP(s[:i]) != nil {
			return s[:i]
		}
	}
	return s
}

func randomBase64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
