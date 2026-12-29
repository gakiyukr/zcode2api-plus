// 代理线路端点与出口探测。对应 Python 版 admin_api.py 的代理段落：
// CRUD、指派，以及 ip.sb / ipwho.is / ipapi.is 三级备援的出口查询。
package adminapi

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zcode2api/internal/proxy"
	"zcode2api/internal/store"
	"zcode2api/internal/vpngate"
	"zcode2api/internal/warp"
)

const probeUserAgent = "zcode2api-plus/2.0"

// proxyProfileView 是回傳給後台的代理線路視圖：WARP 憑證已遮蔽，
// 並附帶 WARP 隧道執行期狀態。
type proxyProfileView struct {
	store.ProxyProfile
	Status      string `json:"status,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	ServerIP    string `json:"server_ip,omitempty"`
	ExitCountry string `json:"exit_country,omitempty"`
	ExitIP      string `json:"exit_ip,omitempty"`
}

func (h *Handler) proxyView(p store.ProxyProfile) proxyProfileView {
	redacted := p
	if p.Warp != nil {
		w := *p.Warp
		w.PrivateKey = ""
		w.AccessToken = ""
		w.EndpointPubKey = ""
		w.DeviceID = ""
		w.EndpointV4 = ""
		w.EndpointV6 = ""
		w.IPv4 = ""
		w.IPv6 = ""
		redacted.Warp = &w
	}
	view := proxyProfileView{ProxyProfile: redacted}
	if h.Warp != nil && p.Kind == "warp" {
		st := h.Warp.Status(p.ID)
		view.Status = st.State
		view.LastError = st.LastError
		view.ExitCountry = st.ExitCountry
		view.ExitIP = st.ExitIP
	}
	if h.VPNGate != nil && p.Kind == "vpngate" {
		st := h.VPNGate.Status(p.ID)
		view.Status = st.State
		view.LastError = st.LastError
		view.ServerIP = st.ServerIP
		view.ExitCountry = st.ExitCountry
		view.ExitIP = st.ExitIP
	}
	return view
}

func (h *Handler) handleListProxies(w http.ResponseWriter, r *http.Request) {
	profiles := h.Store.ListProxyProfiles()
	views := make([]proxyProfileView, 0, len(profiles))
	for _, p := range profiles {
		views = append(views, h.proxyView(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": views})
}

func (h *Handler) handleAddProxy(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	kind := strings.ToLower(strings.TrimSpace(strOf(firstTruthy(payload["kind"]))))
	if kind == "warp" || payload["warp"] != nil {
		h.handleAddWarpProxy(w, r, payload)
		return
	}
	if kind == "vpngate" {
		h.handleAddVPNGateProxy(w, r, payload)
		return
	}
	profile, err := h.Store.AddProxyProfile(
		strOf(firstTruthy(payload["name"])),
		strOf(firstTruthy(payload["url"])),
		payloadEnabled(payload),
	)
	if err != nil {
		writeAPIError(w, errBadRequest(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, h.proxyView(profile))
}

func (h *Handler) handleAddWarpProxy(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	if h.Warp == nil {
		writeAPIError(w, &apiError{http.StatusServiceUnavailable, "WARP 模組未啟用"})
		return
	}
	name := strOf(firstTruthy(payload["name"]))
	country := strings.ToLower(strings.TrimSpace(strOf(firstTruthy(payload["country"]))))
	helperKind := strings.ToLower(strings.TrimSpace(strOf(firstTruthy(payload["helper_kind"]))))
	helper := strings.TrimSpace(strOf(firstTruthy(payload["helper"])))
	profile, err := h.Warp.Create(r.Context(), name, country, helperKind, helper)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, warp.ErrInvalidConfig) ||
			strings.Contains(err.Error(), "已存在") ||
			strings.Contains(err.Error(), "不能為空") {
			status = http.StatusBadRequest
		}
		var apiErr *warp.APIError
		if errors.As(err, &apiErr) {
			status = http.StatusBadGateway
		}
		writeAPIError(w, &apiError{status, err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, h.proxyView(profile))
}

func (h *Handler) handleUpdateProxy(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	profileID := r.PathValue("profile_id")
	var existing *store.ProxyProfile
	for _, p := range h.Store.ListProxyProfiles() {
		if p.ID == profileID {
			cp := p
			existing = &cp
			break
		}
	}
	if existing != nil && existing.Kind == "warp" {
		if h.Warp == nil {
			writeAPIError(w, &apiError{http.StatusServiceUnavailable, "WARP 模組未啟用"})
			return
		}
		country := strings.ToLower(strings.TrimSpace(strOf(firstTruthy(payload["country"]))))
		if _, provided := payload["country"]; !provided && existing.Warp != nil {
			country = existing.Warp.Country
		}
		helperKind := strings.ToLower(strings.TrimSpace(strOf(firstTruthy(payload["helper_kind"]))))
		if _, provided := payload["helper_kind"]; !provided && existing.Warp != nil {
			helperKind = existing.Warp.HelperKind
		}
		helper := strings.TrimSpace(strOf(firstTruthy(payload["helper"])))
		if _, provided := payload["helper"]; !provided && existing.Warp != nil {
			helper = existing.Warp.Helper
		}
		profile, err := h.Warp.Update(
			profileID,
			strOf(firstTruthy(payload["name"])),
			country,
			helperKind,
			helper,
			payloadEnabled(payload),
		)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrNotFound) {
				status = http.StatusNotFound
			}
			writeAPIError(w, &apiError{status, err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, h.proxyView(profile))
		return
	}
	if existing != nil && existing.Kind == "vpngate" {
		if h.VPNGate == nil {
			writeAPIError(w, &apiError{http.StatusServiceUnavailable, "VPN Gate 模組未啟用"})
			return
		}
		country := strings.ToUpper(strings.TrimSpace(strOf(firstTruthy(payload["country"]))))
		if _, provided := payload["country"]; !provided && existing.VPNGate != nil {
			country = existing.VPNGate.Country
		}
		server := strings.TrimSpace(strOf(firstTruthy(payload["server"])))
		if _, provided := payload["server"]; !provided && existing.VPNGate != nil {
			server = existing.VPNGate.Server
		}
		profile, err := h.VPNGate.Update(profileID, strOf(firstTruthy(payload["name"])), country, server, payloadEnabled(payload))
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrNotFound) {
				status = http.StatusNotFound
			}
			writeAPIError(w, &apiError{status, err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, h.proxyView(profile))
		return
	}
	profile, err := h.Store.UpdateProxyProfile(
		profileID,
		strOf(firstTruthy(payload["name"])),
		strOf(firstTruthy(payload["url"])),
		payloadEnabled(payload),
	)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, errNotFound("代理配置不存在"))
			return
		}
		writeAPIError(w, errBadRequest(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, h.proxyView(profile))
}

func (h *Handler) handleDeleteProxy(w http.ResponseWriter, r *http.Request) {
	profileID := r.PathValue("profile_id")
	isWarp, isVPNGate := false, false
	for _, p := range h.Store.ListProxyProfiles() {
		if p.ID == profileID {
			isWarp, isVPNGate = p.Kind == "warp", p.Kind == "vpngate"
			break
		}
	}
	var ok bool
	var err error
	switch {
	case isWarp && h.Warp != nil:
		ok, err = h.Warp.Delete(profileID)
	case isVPNGate && h.VPNGate != nil:
		ok, err = h.VPNGate.Delete(profileID)
	default:
		ok, err = h.Store.DeleteProxyProfile(profileID)
	}
	if err != nil {
		writeError500(w, err)
		return
	}
	if !ok {
		writeAPIError(w, errNotFound("代理配置不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleAssignProxy(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	accountID := strings.TrimSpace(strOf(firstTruthy(payload["account_id"])))
	if accountID == "" {
		writeAPIError(w, errBadRequest("缺少帳號 ID"))
		return
	}
	profileID := strOf(firstTruthy(payload["proxy_id"]))
	ok, err := h.Store.AssignProxyProfile(accountID, profileID)
	if err != nil {
		if errors.Is(err, store.ErrProxyNotFound) {
			writeAPIError(w, errBadRequest(err.Error()))
			return
		}
		writeError500(w, err)
		return
	}
	if !ok {
		writeAPIError(w, errNotFound("帳號不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleTestCurrentProxy(w http.ResponseWriter, r *http.Request) {
	h.writeProbe(r.Context(), w, "")
}

func (h *Handler) handleTestProxy(w http.ResponseWriter, r *http.Request) {
	profileID := r.PathValue("profile_id")
	var target string
	for _, p := range h.Store.ListProxyProfiles() {
		if p.ID == profileID {
			target = p.URL
			break
		}
	}
	if target == "" {
		writeAPIError(w, errNotFound("代理配置不存在"))
		return
	}
	h.writeProbe(r.Context(), w, target)
}

func payloadEnabled(payload map[string]any) bool {
	if v, ok := payload["enabled"]; ok {
		return truthy(v)
	}
	return true
}

// writeProbe 执行出口查询并写响应；全部查询服务失败时返回 502（对齐 Python 版）。
func (h *Handler) writeProbe(ctx context.Context, w http.ResponseWriter, proxyURL string) {
	result, err := h.probe(ctx, proxyURL)
	if err != nil {
		writeAPIError(w, &apiError{
			status: http.StatusBadGateway,
			message: fmt.Sprintf(
				"出口查詢失敗（所有 IP 查詢服務均無回應，%s）", errorTypeName(err)),
		})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// ipProbeProviders 依次尝试的 IP 查询服务（顺序对齐 Python 版）。
var ipProbeProviders = []struct{ name, endpoint string }{
	{"ip.sb", "https://api.ip.sb/geoip"},
	{"ipwho.is", "https://ipwho.is/"},
	{"ipapi.is", "https://api.ipapi.is/"},
}

// probe 經指定出口查詢公網資訊；主服務失敗時自動切換備援，結束後主動關閉閒置連線。
func (h *Handler) probe(ctx context.Context, proxyURL string) (map[string]any, error) {
	client, transport, err := newProbeClient(proxyURL)
	if err != nil {
		return nil, err
	}
	defer transport.CloseIdleConnections()
	started := time.Now()
	var lastErr error
	for _, p := range ipProbeProviders {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result, err := fetchIPInfo(ctx, client, p.name, p.endpoint)
		if err == nil {
			result["latency_ms"] = time.Since(started).Milliseconds()
			return result, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no probe provider attempted")
	}
	return nil, lastErr
}

// newProbeClient 構造帶 12s 超時的探測客戶端：空代理沿用環境代理，指定代理透過
// proxy.NewTransport 統一支援 http/https/socks4/socks5/socks5h。
func newProbeClient(proxyURL string) (*http.Client, *http.Transport, error) {
	var (
		transport *http.Transport
		err       error
	)
	if strings.TrimSpace(proxyURL) == "" {
		transport = http.DefaultTransport.(*http.Transport).Clone()
	} else {
		transport, err = proxy.NewTransport(proxyURL, 12*time.Second)
		if err != nil {
			return nil, nil, err
		}
	}
	return &http.Client{Timeout: 12 * time.Second, Transport: transport}, transport, nil
}

// probeGet 以探測專用 UA 並透傳請求上下文發起 GET。
func probeGet(ctx context.Context, client *http.Client, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", probeUserAgent)
	return client.Do(req)
}

// fetchIPInfo 查询单个 IP 服务并整理结果；ASN 缺失时向 hackertarget 补查
// （补查失败仍保留 IP 结果，对齐 Python 版）。
func fetchIPInfo(ctx context.Context, client *http.Client, source, endpoint string) (map[string]any, error) {
	resp, err := probeGet(ctx, client, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 { // raise_for_status
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	result, err := parseIPLookup(payload)
	if err != nil {
		return nil, err
	}
	if ip, _ := result["ip"].(string); result["asn"] == "" && ip != "" {
		if asn, operator, err := lookupASN(ctx, client, ip); err == nil {
			result["asn"] = asn
			if result["operator"] == "" {
				result["operator"] = operator
			}
		}
	}
	result["ok"] = true
	result["source"] = source
	return result, nil
}

// parseIPLookup 将不同 IP 查询服务的字段整理成稳定的后台 API 格式
// （对齐 Python _parse_ip_lookup）。
func parseIPLookup(payload map[string]any) (map[string]any, error) {
	connection, _ := payload["connection"].(map[string]any)
	ip := strings.TrimSpace(strOf(firstTruthy(payload["ip"])))
	if ip == "" {
		return nil, errors.New("查詢服務未回傳 IP")
	}
	asn := strings.ToUpper(strings.TrimSpace(strOf(firstTruthy(
		payload["asn"], payload["asn_num"], connection["asn"]))))
	if asn != "" && !strings.HasPrefix(asn, "AS") {
		asn = "AS" + asn
	}
	operator := strings.TrimSpace(strOf(firstTruthy(
		payload["asn_organization"], payload["asn_org"], payload["company_name"],
		payload["organization"], payload["isp"], connection["org"], connection["isp"],
	)))
	return map[string]any{
		"ip":       ip,
		"asn":      asn,
		"operator": operator,
		"country":  strings.TrimSpace(strOf(firstTruthy(payload["country"]))),
		"country_code": strings.ToUpper(strings.TrimSpace(strOf(firstTruthy(
			payload["country_code"], payload["cc"])))),
	}, nil
}

// lookupASN 查询并解析 hackertarget 备援 ASN 服务（单行 CSV 回应）。
func lookupASN(ctx context.Context, client *http.Client, ip string) (string, string, error) {
	resp, err := probeGet(ctx, client, "https://api.hackertarget.com/aslookup/?q="+url.QueryEscape(ip))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", err
	}
	return parseASLookup(string(body))
}

// parseASLookup 对齐 Python _parse_as_lookup：第一行 CSV，row[1]=asn、row[3]=运营方。
func parseASLookup(raw string) (string, string, error) {
	rec, err := csv.NewReader(strings.NewReader(strings.TrimSpace(raw))).Read()
	if err != nil || len(rec) < 2 {
		return "", "", errors.New("ASN 查詢服務回應格式無效")
	}
	asn := strings.ToUpper(strings.TrimSpace(rec[1]))
	if asn == "" {
		return "", "", errors.New("ASN 查詢服務未回傳 ASN")
	}
	if !strings.HasPrefix(asn, "AS") {
		asn = "AS" + asn
	}
	operator := ""
	if len(rec) > 3 {
		operator = strings.TrimSpace(rec[3])
	}
	return asn, operator, nil
}

// errorTypeName 近似 Python 的 type(last_error).__name__：取错误链最深一层的类型名。
func errorTypeName(err error) string {
	for unwrapped := errors.Unwrap(err); unwrapped != nil; {
		err = unwrapped
		unwrapped = errors.Unwrap(err)
	}
	name := fmt.Sprintf("%T", err)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimPrefix(name, "*")
}

// handleAddVPNGateProxy 建立 VPN Gate 直接出口。
func (h *Handler) handleAddVPNGateProxy(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	if h.VPNGate == nil {
		writeAPIError(w, &apiError{http.StatusServiceUnavailable, "VPN Gate 模組未啟用"})
		return
	}
	name := strOf(firstTruthy(payload["name"]))
	country := strings.ToUpper(strings.TrimSpace(strOf(firstTruthy(payload["country"]))))
	server := strings.TrimSpace(strOf(firstTruthy(payload["server"])))
	profile, err := h.VPNGate.Create(r.Context(), name, country, server)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, vpngate.ErrInvalidConfig) ||
			strings.Contains(err.Error(), "已存在") ||
			strings.Contains(err.Error(), "不能為空") {
			status = http.StatusBadRequest
		}
		writeAPIError(w, &apiError{status, err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, h.proxyView(profile))
}

// handleVPNGateCountries 回傳 VPN Gate 相容節點的國家統計（供後台下拉選單）。
func (h *Handler) handleVPNGateCountries(w http.ResponseWriter, r *http.Request) {
	if h.VPNGate == nil {
		writeAPIError(w, &apiError{http.StatusServiceUnavailable, "VPN Gate 模組未啟用"})
		return
	}
	countries, err := h.VPNGate.Countries(r.Context())
	if err != nil {
		writeAPIError(w, &apiError{http.StatusBadGateway, err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"countries": countries})
}
