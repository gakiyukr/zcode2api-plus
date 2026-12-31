// 账号池、验证码、设置、导入导出端点。
// 对应 Python 版 admin_api.py 的对应段落；M6 OAuth 登录留 stub 接入点。
package adminapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zcode2api/internal/gateway"
	"zcode2api/internal/model"
	"zcode2api/internal/proxy"
	"zcode2api/internal/store"
)

func (h *Handler) handleVerify(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	quotaPool := map[string]int{}
	for _, p := range store.Providers {
		n := 0
		for _, a := range h.Store.ListAccounts(p) {
			if a.IsSelectable(now) {
				n++
			}
		}
		quotaPool[p] = n
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers":              store.Providers,
		"gateway_key_set":        h.Store.GatewayKey() != "",
		"quota_refresh_interval": h.Store.QuotaRefreshInterval(),
		"quota_pool":             quotaPool,
	})
}

func (h *Handler) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, stats := h.accountSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":  accounts,
		"stats":     stats,
		"providers": store.Providers,
		"models":    gateway.AvailableModels,
		"proxies":   h.Store.ListProxyProfiles(),
		"ts":        nowFloat(),
	})
}

func (h *Handler) handleAddAccounts(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	provider := model.ProviderZai
	if v, ok := payload["provider"]; ok {
		provider = strOf(v)
	}
	if !allowedProvider(provider) {
		writeAPIError(w, errBadRequest("不支持的 provider"))
		return
	}
	tokens := parseTokens(payload["tokens"])
	if len(tokens) == 0 {
		writeAPIError(w, errBadRequest("请输入至少一个 Token / API Key"))
		return
	}

	hasProfile := false
	if _, ok := payload["proxy_id"]; ok { // 按键存在判定，与 Python "proxy_id" in payload 一致
		hasProfile = true
	}
	profileID := strOf(firstTruthy(payload["proxy_id"]))
	if profileID != "" && !h.profileExists(profileID) {
		writeAPIError(w, errBadRequest("代理配置不存在"))
		return
	}

	hasProxy := false
	var proxyURL *string
	if v, ok := payload["proxy_url"]; ok && !hasProfile {
		u, err := proxy.NormalizeProxyURL(strOf(v))
		if err != nil {
			writeAPIError(w, errBadRequest(err.Error()))
			return
		}
		hasProxy = true
		proxyURL = u
	}

	added := []string{}
	seen := map[string]bool{}
	for _, tok := range tokens {
		if seen[tok] {
			continue // 去重保序（对齐 dict.fromkeys）
		}
		seen[tok] = true
		name := strOf(firstTruthy(payload["name"]))
		if name == "" {
			name = fmt.Sprintf("%s-%d", provider, len(h.Store.ListAccounts(provider))+1)
		}
		acc, err := h.Store.AddAccount(provider, name, tok)
		if err != nil {
			writeError500(w, err)
			return
		}
		if hasProfile {
			if _, err := h.Store.AssignProxyProfile(acc.ID, profileID); err != nil {
				writeError500(w, err)
				return
			}
		} else if hasProxy {
			if err := h.Store.Update(acc.Provider, acc.ID, func(a *model.Account) {
				a.ProxyURL = proxyURL
			}); err != nil {
				writeError500(w, err)
				return
			}
		}
		added = append(added, acc.ID)
	}
	// 对新增的 jwt 账号立即刷新一次额度（仅 zai；对齐 add_accounts 尾段）
	addedSet := map[string]bool{}
	for _, id := range added {
		addedSet[id] = true
	}
	fresh := []*model.Account{}
	for _, a := range h.Store.ListAccounts(provider) {
		if addedSet[a.ID] && a.Mode == "jwt" {
			fresh = append(fresh, a)
		}
	}
	if len(fresh) > 0 {
		h.Quota.RefreshAccounts(fresh)
		// 入池即自动领取（后台 fire-and-forget；对齐 Python add_accounts 尾段）
		for _, acc := range fresh {
			h.scheduleAutoClaim(acc)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(added), "ids": added})
}

// parseTokens 归一 tokens 字段：字符串按行拆分、数组逐项 strip，过滤空值。
func parseTokens(raw any) []string {
	var out []string
	appendToken := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	switch t := raw.(type) {
	case string:
		for _, line := range strings.Split(t, "\n") {
			appendToken(line)
		}
	case []any:
		for _, item := range t {
			appendToken(strOf(item))
		}
	}
	return out
}

func allowedProvider(p string) bool {
	for _, provider := range store.Providers {
		if provider == p {
			return true
		}
	}
	return false
}

func (h *Handler) profileExists(profileID string) bool {
	for _, p := range h.Store.ListProxyProfiles() {
		if p.ID == profileID {
			return true
		}
	}
	return false
}

// handleDeleteAccounts 请求体直接是账号 ID 字符串数组（对齐 Python Body(list[str])）。
func (h *Handler) handleDeleteAccounts(w http.ResponseWriter, r *http.Request) {
	var ids []string
	if err := json.NewDecoder(r.Body).Decode(&ids); err != nil {
		writeAPIError(w, errBadRequest("请求体应为账号 ID 数组"))
		return
	}
	deleted := 0
	var failed []string
	for _, aid := range ids {
		acc := h.Store.FindAny(aid)
		if acc == nil {
			continue
		}
		ok, err := h.Store.RemoveAccount(acc.Provider, aid)
		switch {
		case err != nil:
			// 落库失败必须让调用方知道：吞掉错误会返回 200 而账号仍在库里，
			// 前端据此提示「已删除」，管理员以为已撤销凭证。
			failed = append(failed, aid)
		case ok:
			deleted++
		}
	}
	resp := map[string]any{"deleted": deleted}
	if len(failed) > 0 {
		resp["failed"] = failed
		resp["detail"] = fmt.Sprintf("部分帳號刪除失敗：%s", strings.Join(failed, ", "))
		writeJSON(w, http.StatusInternalServerError, resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// maxBatchAccountIDs 限制單次批量操作規模，避免管理端誤送整庫 ID 或惡意請求
// 長時間佔住 Store 鎖。
const maxBatchAccountIDs = 1000

// handleBatchAccounts 批量修改帳號：啟用／停用調用，或統一套用代理線路。
// 與單筆端點共用 Store.SetEnabled / AssignProxyProfile，保持狀態語義一致；
// 不存在的 ID 放入 not_found，落庫失敗的 ID 放入 failed 並回 500。
func (h *Handler) handleBatchAccounts(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	action := strings.TrimSpace(strOf(payload["action"]))
	switch action {
	case "enable", "disable", "set_proxy":
	default:
		writeAPIError(w, errBadRequest("不支援的批量操作"))
		return
	}

	rawIDs, ok := payload["ids"].([]any)
	if !ok || len(rawIDs) == 0 {
		writeAPIError(w, errBadRequest("請選擇至少一個帳號"))
		return
	}
	ids := make([]string, 0, min(len(rawIDs), maxBatchAccountIDs))
	seen := make(map[string]bool, len(rawIDs))
	for _, raw := range rawIDs {
		id, ok := raw.(string)
		if !ok {
			writeAPIError(w, errBadRequest("帳號 ID 必須是字串"))
			return
		}
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		if len(ids) >= maxBatchAccountIDs {
			writeAPIError(w, errBadRequest(fmt.Sprintf("一次最多操作 %d 個帳號", maxBatchAccountIDs)))
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		writeAPIError(w, errBadRequest("請選擇至少一個帳號"))
		return
	}

	var profileID string
	if action == "set_proxy" {
		if _, ok := payload["proxy_id"]; !ok {
			writeAPIError(w, errBadRequest("缺少代理線路 ID"))
			return
		}
		// null / 空字串表示直連；非空必須是現有線路，避免批量寫入失效代理。
		profileID = strOf(firstTruthy(payload["proxy_id"]))
		if profileID != "" && !h.profileExists(profileID) {
			writeAPIError(w, errBadRequest("代理配置不存在"))
			return
		}
	}

	updated := 0
	notFound := make([]string, 0)
	failed := make([]string, 0)
	for _, id := range ids {
		switch action {
		case "enable", "disable":
			acc := h.Store.FindAny(id)
			if acc == nil {
				notFound = append(notFound, id)
				continue
			}
			ok, err := h.Store.SetEnabled(acc.Provider, id, action == "enable")
			if err != nil {
				failed = append(failed, id)
				continue
			}
			if !ok {
				notFound = append(notFound, id)
				continue
			}
			updated++
		case "set_proxy":
			ok, err := h.Store.AssignProxyProfile(id, profileID)
			if err != nil {
				// 線路在預校驗後被並發刪除屬於管理端競爭，逐號返回失敗而不是
				// 靜默跳過，讓管理員知道哪些帳號仍停在舊線路。
				failed = append(failed, id)
				continue
			}
			if !ok {
				notFound = append(notFound, id)
				continue
			}
			updated++
		}
	}

	resp := map[string]any{"updated": updated}
	if len(notFound) > 0 {
		resp["not_found"] = notFound
	}
	if len(failed) > 0 {
		resp["failed"] = failed
		resp["detail"] = fmt.Sprintf("部分帳號批量操作失敗：%s", strings.Join(failed, ", "))
		writeJSON(w, http.StatusInternalServerError, resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleEditAccount(w http.ResponseWriter, r *http.Request) {
	acc := h.Store.FindAny(r.PathValue("account_id"))
	if acc == nil {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	hasProfile := false
	if _, ok := payload["proxy_id"]; ok {
		hasProfile = true
	}
	profileID := strOf(firstTruthy(payload["proxy_id"]))
	if profileID != "" && !h.profileExists(profileID) {
		writeAPIError(w, errBadRequest("代理配置不存在"))
		return
	}

	// 在快照上完成校验与组装，只记录「本次要改哪些字段」；
	// 落库时在 Store 锁内重新取当前对象，逐字段套用。
	// 不能整体覆盖：快照可能已陈旧（并发请求刚把账号标成 invalid/cooling），
	// 整体写回会把这些状态改动冲掉。
	var (
		setName           *string
		setSecret         *model.Account // 仅借其 Mode/JWTToken/APIKey 三字段
		setProxy          bool           // proxy_url 字段是否出现（值可为 nil = 清空）
		proxyURL          *string
		clearProxyID      bool
		setDisabledModels []string
	)
	if v, ok := payload["name"]; ok && truthy(v) {
		name := strings.TrimSpace(strOf(v))
		setName = &name
	}
	if secret := firstTruthy(payload["token"], payload["secret"]); truthy(secret) {
		s := strings.TrimSpace(strOf(secret))
		cred := &model.Account{}
		if strings.Count(s, ".") == 2 && acc.Provider == model.ProviderZai {
			cred.Mode = "jwt"
			cred.JWTToken = &s
		} else {
			cred.Mode = "apiKey"
			cred.APIKey = &s
		}
		setSecret = cred
	}
	if v, ok := payload["proxy_url"]; ok && !hasProfile {
		// 用 = 而非 := 赋值到外层 proxyURL：:= 会新建内层变量，
		// 闭包捕获的仍是外层那个，写入就变成了空操作。
		var err error
		proxyURL, err = proxy.NormalizeProxyURL(strOf(v))
		if err != nil {
			writeAPIError(w, errBadRequest(err.Error()))
			return
		}
		if !sameStringPtr(proxyURL, acc.ProxyURL) {
			clearProxyID = true // 改为手工代理时解除线路指派
		}
		// NormalizeProxyURL("") 返回 nil 表示「清空代理」，与「字段未提供」
		// 是两种语义，必须用 setProxy 区分，不能只看值是否为 nil。
		setProxy = true
	}
	if v, ok := payload["disabled_models"]; ok {
		models, apiErr := parseDisabledModels(v)
		if apiErr != nil {
			writeAPIError(w, apiErr)
			return
		}
		setDisabledModels = models
	}

	// 先指派线路再套用其他字段：AssignProxyProfile 自带锁，不能放进 Update
	// 闭包（会死锁），而它可能因 profile 已被并发删除而失败。放在前面，失败时
	// 其余字段尚未落库，避免「回 500 但 name/secret 已生效」的半套用。
	if hasProfile {
		if _, err := h.Store.AssignProxyProfile(acc.ID, profileID); err != nil {
			writeError500(w, err)
			return
		}
	}

	if err := h.Store.Update(acc.Provider, acc.ID, func(a *model.Account) {
		if setName != nil {
			a.Name = *setName
		}
		if setSecret != nil {
			a.Mode = setSecret.Mode
			a.JWTToken = setSecret.JWTToken
			a.APIKey = setSecret.APIKey
			// 已停用或已歸檔屬管理員強狀態，更換憑證時不得強制刷回 active
			if a.Enabled && a.ArchivedAt == nil && a.Status != model.StatusDisabled {
				a.Status = model.StatusActive
			}
			a.LastError = nil
		}
		if setProxy {
			a.ProxyURL = proxyURL
			if clearProxyID {
				a.ProxyID = nil
			}
		}
		if setDisabledModels != nil {
			a.SetDisabledModels(setDisabledModels)
		}
	}); err != nil {
		writeError500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// parseDisabledModels 校验停用模型列表：数组、不超过 64 项、每项为 ≤100 字符的字符串。
func parseDisabledModels(raw any) ([]string, *apiError) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errBadRequest("停用模型必須是陣列")
	}
	if len(list) > 64 {
		return nil, errBadRequest("停用模型數量過多")
	}
	models := make([]string, 0, len(list))
	for _, item := range list {
		s, isStr := item.(string)
		if !isStr || len(strings.TrimSpace(s)) > 100 {
			return nil, errBadRequest("停用模型格式無效")
		}
		models = append(models, s)
	}
	return models, nil
}

func sameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (h *Handler) handleSetEnabled(w http.ResponseWriter, r *http.Request) {
	acc := h.Store.FindAny(r.PathValue("account_id"))
	if acc == nil {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	enabled := true
	if v, ok := payload["enabled"]; ok {
		enabled = truthy(v) // 对齐 bool(payload.get("enabled", True))：null 视为假
	}
	if ok, err := h.Store.SetEnabled(acc.Provider, acc.ID, enabled); err != nil {
		writeError500(w, err)
		return
	} else if !ok {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleSetArchived(w http.ResponseWriter, r *http.Request) {
	acc := h.Store.FindAny(r.PathValue("account_id"))
	if acc == nil {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	archived := true
	if v, ok := payload["archived"]; ok {
		archived = truthy(v)
	}
	if ok, err := h.Store.SetArchived(acc.Provider, acc.ID, archived); err != nil {
		writeError500(w, err)
		return
	} else if !ok {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleRefreshAll(w http.ResponseWriter, r *http.Request) {
	// 对齐 refresh：payload.all → 全部 zai jwt 账号；否则按 ids 过滤（仅 jwt）。
	// 请求体可空（FastAPI Body(default=None) 语义）。
	payload := map[string]any{}
	if raw, err := io.ReadAll(r.Body); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			writeAPIError(w, errBadRequest("请求体不是合法 JSON"))
			return
		}
	}
	// 与后台周期监控同一套筛选（quota.Monitor）：跳过已归档与已停用账号。
	// store.SetArchived 的契约是「调度、领取、刷新全部跳过」，而刷新还会经
	// handleBillingResponse 把归档账号的状态写回 active，与归档语义冲突。
	var targets []*model.Account
	if truthy(payload["all"]) {
		for _, a := range h.Store.ListAccounts(model.ProviderZai) {
			if a.Mode == "jwt" && a.ArchivedAt == nil && a.Status != model.StatusDisabled {
				targets = append(targets, a)
			}
		}
	} else {
		ids := map[string]bool{}
		if raw, ok := payload["ids"].([]any); ok {
			for _, v := range raw {
				if s, ok := v.(string); ok {
					ids[s] = true
				}
			}
		}
		for _, a := range h.Store.ListAccounts("") {
			if ids[a.ID] && a.Mode == "jwt" && a.ArchivedAt == nil && a.Status != model.StatusDisabled {
				targets = append(targets, a)
			}
		}
	}
	summary := h.Quota.RefreshAccounts(targets)
	writeJSON(w, http.StatusOK, map[string]any{"summary": summary, "count": len(targets)})
}

func (h *Handler) handleRefreshAccount(w http.ResponseWriter, r *http.Request) {
	acc := h.Store.FindAny(r.PathValue("account_id"))
	if acc == nil {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	// 归档账号不参与刷新（与周期监控、批量刷新一致）：刷新会把它写回 active，
	// 与「归档即停止调用」的语义冲突。
	if acc.ArchivedAt != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"message": "账号已归档，不参与额度刷新",
		})
		return
	}
	if acc.Mode != "jwt" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"message": "仅 Coding Plan (JWT) 账号支持额度查询",
		})
		return
	}
	res := h.Quota.FetchQuota(acc)
	// FetchQuota 在锁内落库，这里重新取快照以反映最新状态
	updated := h.Store.FindAny(r.PathValue("account_id"))
	if updated == nil {
		updated = acc
	}
	_, hasErr := res["error"]
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      !hasErr,
		"result":  res,
		"account": updated.PublicView(time.Now()),
	})
}

func (h *Handler) handleResetStats(w http.ResponseWriter, r *http.Request) {
	acc := h.Store.FindAny(r.PathValue("account_id"))
	if acc == nil {
		writeAPIError(w, errNotFound("账号不存在"))
		return
	}
	if err := h.Store.Update(acc.Provider, acc.ID, func(a *model.Account) {
		a.ResetTokenStats()
	}); err != nil {
		writeError500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleCaptchaConfig(w http.ResponseWriter, r *http.Request) {
	cfg := h.Captcha.FetchConfig(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": cfg.Enabled,
		"prefix":  cfg.Prefix,
		"region":  cfg.Region,
		"sceneId": cfg.SceneID,
	})
}

func (h *Handler) handleCaptchaSubmit(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	param := strings.TrimSpace(strOf(firstTruthy(payload["verify_param"])))
	if param == "" {
		writeAPIError(w, errBadRequest("verify_param 不能为空"))
		return
	}
	cfg := h.Captcha.FetchConfig(r.Context())
	if err := h.Captcha.SetManualParam(param, cfg.Region); err != nil {
		writeAPIError(w, errBadRequest(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	capCfg := h.Auth.CapConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"admin_key":              h.Store.AdminKey(),
		"gateway_key":            h.Store.GatewayKey(),
		"quota_refresh_interval": h.Store.QuotaRefreshInterval(),
		"claim_auto_enabled":     h.Store.ClaimAutoEnabled(),
		"claim_refresh_interval": h.Store.ClaimRefreshInterval(),
		// 邀请码回显给管理员（后台已鉴权）；空值表示访客入口关闭
		"guest_invite_code": h.Auth.InviteCode(),
		// 人机验证配置；三项对应 Cap 后台给出的值，全空表示未启用
		"cap_instance": capCfg.Instance,
		"cap_site_key": capCfg.SiteKey,
		"cap_secret":   capCfg.Secret,
	})
}

func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	payload, apiErr := decodeBody(r)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	// 先把全部字段验证一遍再落库。逐段「验证一段写一段」会让中途失败留下半套
	// 生效的配置：管理员收到 500 以为整批没生效，实际前面的字段已经写进去了。
	// 改密码正是为了撤销泄露时，「以为失败但已轮换」会让人用旧密码重试到锁死。
	type setting struct{ key, value string }
	var pending []setting

	if v, ok := payload["admin_key"]; ok {
		key := strings.TrimSpace(strOf(v))
		if key == "" {
			writeAPIError(w, errBadRequest("后台密钥不能为空"))
			return
		}
		pending = append(pending, setting{"admin_key", key})
	}
	if v, ok := payload["gateway_key"]; ok {
		key := strings.TrimSpace(strOf(v))
		if key == "" {
			// 网关密钥必填：存空值会让 verify_gateway_key 拒绝所有请求，而非回到免鉴权
			writeAPIError(w, errBadRequest("网关 API Key 不能为空"))
			return
		}
		pending = append(pending, setting{"gateway_key", key})
	}
	if v, ok := payload["guest_invite_code"]; ok {
		// 空值合法：表示关闭访客入口（与 admin_key/gateway_key 的必填语义相反）
		pending = append(pending, setting{"guest_invite_code", strings.TrimSpace(strOf(v))})
	}
	_, hasCapInstance := payload["cap_instance"]
	_, hasCapSiteKey := payload["cap_site_key"]
	_, hasCapSecret := payload["cap_secret"]
	if hasCapInstance || hasCapSiteKey || hasCapSecret {
		instance := strings.TrimSpace(strOf(payload["cap_instance"]))
		siteKey := strings.TrimSpace(strOf(payload["cap_site_key"]))
		secret := strings.TrimSpace(strOf(payload["cap_secret"]))

		// 任一为空即视为停用，此时三项一起清空：留下残值会让下次启用时
		// 混进上一次的旧值，而管理员以为自己填的是新组合。
		if instance == "" || siteKey == "" || secret == "" {
			if instance != "" || siteKey != "" || secret != "" {
				// 部分填写：不静默接受，否则管理员以为已启用实则没有
				writeAPIError(w, errBadRequest("人机验证需同时填写实例地址、Site Key 与密钥；三项皆留空即停用"))
				return
			}
		} else if !strings.HasPrefix(instance, "http://") && !strings.HasPrefix(instance, "https://") {
			writeAPIError(w, errBadRequest("实例地址必须以 http:// 或 https:// 开头"))
			return
		}
		// 三项作为一组写入：分开写会让「改了地址但没改 site key」的中间态落库，
		// 那一刻校验指向旧组合而全部失败。
		pending = append(pending,
			setting{"cap_instance", instance},
			setting{"cap_site_key", siteKey},
			setting{"cap_secret", secret})
	}
	if v, ok := payload["quota_refresh_interval"]; ok {
		interval, valid := pyInt(v)
		if !valid {
			writeAPIError(w, errBadRequest("刷新间隔必须是非负整数"))
			return
		}
		pending = append(pending, setting{"quota_refresh_interval", strconv.Itoa(max(0, interval))})
	}
	if v, ok := payload["claim_auto_enabled"]; ok {
		enabled, valid := pyBool(v)
		if !valid {
			writeAPIError(w, errBadRequest("自動領取開關必須是布林值"))
			return
		}
		value := "0"
		if enabled {
			value = "1"
		}
		pending = append(pending, setting{"claim_auto_enabled", value})
	}
	if v, ok := payload["claim_refresh_interval"]; ok {
		interval, valid := pyInt(v)
		if !valid || interval < 60 {
			writeAPIError(w, errBadRequest("檢查間隔必須是至少 60 秒的整數"))
			return
		}
		pending = append(pending, setting{"claim_refresh_interval", strconv.Itoa(interval)})
	}

	// 验证全部通过后才落库。单次写入仍可能在中途失败（磁盘满、DB 只读），
	// 此时已写入的字段会生效——SetSetting 逐条提交，没有跨字段事务。这是
	// 有意的取舍：把「验证」与「落库」分开已经消除了最主要的半套用来源
	// （非法值导致的拒绝），而落库期故障本就无法靠重试整批来「撤销」。
	// 失败时返回 500，管理员重试整批即可把剩下的字段补齐。
	claimSettingsChanged := false
	for _, kv := range pending {
		if err := h.Store.SetSetting(kv.key, kv.value); err != nil {
			writeError500(w, err)
			return
		}
		if strings.HasPrefix(kv.key, "claim_") {
			claimSettingsChanged = true
		}
	}
	if claimSettingsChanged && h.ClaimMonitor != nil {
		h.ClaimMonitor.NotifySettingsChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// pyBool 解析設定頁送來的布林值（JSON bool、0/1 數值或常見字串）。
func pyBool(v any) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case float64:
		if t == 0 {
			return false, true
		}
		if t == 1 {
			return true, true
		}
		return false, false
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
	}
	return false, false
}

// pyInt 对应 Python int() 的宽松转换：float 截断、数字字符串解析、bool 转换；
// 其余类型（null/数组/对象）视为 TypeError。
func pyInt(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	}
	return 0, false
}

// handleExport 导出含明文凭证，仅用于备份/迁移（对齐 Python 版）。
func (h *Handler) handleExport(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.Store.Export())
}

func (h *Handler) handleImport(w http.ResponseWriter, r *http.Request) {
	var payload store.ImportPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeAPIError(w, errBadRequest("请求体不是合法 JSON"))
		return
	}
	count, err := h.Store.ImportAccounts(payload)
	if err != nil {
		writeError500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": count})
}
