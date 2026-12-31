// Package upstream 构造对 ZCode 上游的请求。
// 对应 Python 版 app/agent.py：按账号凭证选端点、组装请求头。
// 实际发送与流式透传在 internal/gateway。
//
// 请求形态对齐 ZCode 4.2.1 官方客户端（移植自 magpie 0.1.89 的 zcode 插件，
// MIT License, Copyright (c) 2026 yetone；prompt 文本取自 ZCode 4.x 源码）：
// 上游对 Start Plan 请求做 prompt 文本与请求头的逐项校验，不合形态的请求
// 返回 405/3012 "request has been blocked due to unusual activity"，而官方
// 客户端同机同账号畅通。
package upstream

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"zcode2api/internal/config"
	"zcode2api/internal/fingerprint"
	"zcode2api/internal/model"
	"zcode2api/internal/util"
)

//go:embed zcode_system.json
var zcodeSystemJSON []byte

var (
	zcodeOnce sync.Once
	zcodeText *zcodePrompts
)

// zcodePrompts 是 zcode_system.json 的结构：ZCode 4.x 官方客户端的
// system 提示词段文本。上游按 byte-for-byte 校验前两块；第三块按官方
// ContextBuilder 的顺序拼接动态段（行为、技能指引、上下文管理、收尾、
// 记忆、调用方 system），环境／桌面上下文／模型身份／日期则放进首个
// meta user turn（4.1.2+ 的 input attachment 形态）。
type zcodePrompts struct {
	CliPrefix         string   `json:"cliPrefix"`
	StableSections    []string `json:"stableSections"`
	DynamicBehavior   string   `json:"dynamicBehavior"`
	SessionGuidance   string   `json:"sessionGuidance"`
	ContextManagement string   `json:"contextManagement"`
	FinishingWork     string   `json:"finishingWork"`
	MemoryNotes       string   `json:"memoryNotes"`
	DesktopContext    string   `json:"desktopContext"`
	PoweredBy         string   `json:"poweredBy"`
	Environment       struct {
		Heading        string `json:"heading"`
		InvokedLine    string `json:"invokedLine"`
		CwdLabel       string `json:"cwdLabel"`
		GitLabel       string `json:"gitLabel"`
		GitYes         string `json:"gitYes"`
		GitNo          string `json:"gitNo"`
		PlatformLabel  string `json:"platformLabel"`
		ShellLabel     string `json:"shellLabel"`
		OsVersionLabel string `json:"osVersionLabel"`
		UntrustedNote  string `json:"untrustedNote"`
	} `json:"environment"`
	Context struct {
		CurrentDateLine string `json:"currentDateLine"`
	} `json:"context"`
}

// ZcodePrompts 返回官方提示词段（JSON 解析失败时为 nil，调用方跳过注入）。
func ZcodePrompts() *zcodePrompts {
	zcodeOnce.Do(func() {
		var p zcodePrompts
		if err := json.Unmarshal(zcodeSystemJSON, &p); err != nil || p.CliPrefix == "" {
			return
		}
		zcodeText = &p
	})
	return zcodeText
}

// Request 构造结果：目标 URL 与请求头。
type Request struct {
	URL     string
	Headers map[string]string
}

// BuildRequest 对应 Python 版 build_request：
// JWT 账号走 zcode.z.ai 主端点（Bearer），API Key 账号走 api.z.ai 回退端点（x-api-key）。
// verifyParam/verifyRegion 为验证码令牌（仅 JWT 账号）；incomingHeaders 只用于
// 提取会话键，不再透传任何客户端请求头（严格白名单）。
//
// 固定头对齐官方 4.2.1 客户端的 messages 请求（magpie startHeaders）：
// Start Plan（zcode.z.ai）请求携带账号专属 X-Device-Mid；Coding Plan
// （api.z.ai）请求不携带该头，设备身份仅经 body 的 metadata.user_id 传递。
func BuildRequest(acc *model.Account, verifyParam, verifyRegion string, incomingHeaders map[string]string) (Request, error) {
	return BuildRequestForCredential(acc, "", verifyParam, verifyRegion, incomingHeaders)
}

// BuildRequestForCredential 以指定憑證模式建構請求；credentialMode 為空時沿用
// 帳號自身的 Mode。雙憑證降級只在同一次嘗試內覆寫模式，不修改持久化帳號。
func BuildRequestForCredential(acc *model.Account, credentialMode, verifyParam, verifyRegion string, incomingHeaders map[string]string) (Request, error) {
	var targetURL, authHeader, authValue string
	startPlan := false
	if acc.Provider == model.ProviderZai {
		mode := acc.Mode
		if credentialMode == "jwt" || credentialMode == "apiKey" {
			mode = credentialMode
		}
		switch {
		case mode == "jwt" && acc.JWTToken != nil:
			targetURL = config.UpstreamZai
			authHeader, authValue = "Authorization", "Bearer "+*acc.JWTToken
			startPlan = true
		case mode == "apiKey" && acc.APIKey != nil:
			targetURL = config.UpstreamZaiFallback
			authHeader, authValue = "x-api-key", *acc.APIKey
		case acc.JWTToken != nil:
			// 指定模式缺少憑證時退回帳號既有憑證，避免一次降級失敗讓請求直接中斷。
			targetURL = config.UpstreamZai
			authHeader, authValue = "Authorization", "Bearer "+*acc.JWTToken
			startPlan = true
		case acc.APIKey != nil:
			targetURL = config.UpstreamZaiFallback
			authHeader, authValue = "x-api-key", *acc.APIKey
		default:
			return Request{}, errors.New("账号缺少有效凭证")
		}
	} else {
		return Request{}, fmt.Errorf("未知提供商: %s", acc.Provider)
	}

	device := accountDeviceMid(acc)
	sessionID := AccountSessionID(incomingHeaders, device)
	sku := fingerprint.For(acc)

	// 固定頭一律用 Go 的規範化形式（或明確小寫鍵），並於透傳客戶端頭之後寫回。
	// X-Title 對齊 ZCode 桌面端（Z Code@electron，magpie 0.1.55 實證）；
	// x-session-id 供上游 prompt cache 定位快取節點（不帶時長對話快取命中率極低）。
	fixed := map[string]string{
		"Content-Type":         "application/json",
		authHeader:             authValue,
		"Anthropic-Version":    "2023-06-01",
		"User-Agent":           config.UserAgent,
		"X-ZCode-App-Version":  config.ZcodeClientVersion,
		"X-ZCode-Agent":        "glm",
		"HTTP-Referer":         "https://zcode.z.ai",
		"X-Title":              "Z Code@electron",
		"X-Release-Channel":    "production",
		"X-Client-Language":    sku.Language,
		"X-Client-Timezone":    sku.Timezone,
		"X-Platform":           sku.Platform,
		"X-Os-Category":        sku.OsCategory,
		"X-Os-Version":         sku.OsVersion,
		"x-request-id":         util.NewUUID(),
		"x-session-id":         sessionID,
		"x-zcode-session-type": "main",
		"x-zcode-trace-id":     util.NewUUID(),
		"x-zcode-query-source": "main_turn",
	}
	// ZCode 4.x 的 Start Plan 請求在每個請求上帶 X-Device-Mid（magpie 0.1.78）。
	if startPlan && strings.TrimSpace(device) != "" {
		fixed["X-Device-Mid"] = device
	}
	if verifyParam != "" {
		fixed["X-Aliyun-Captcha-Verify-Param"] = verifyParam
		if verifyRegion != "" {
			fixed["X-Aliyun-Captcha-Verify-Region"] = verifyRegion
		}
	}

	// 官方 messages 请求只携带固定头；未知/第三方私有头一律不透传，
	// 避免把 agent、反代与计费特征带进上游（严格白名单）。
	headers := make(map[string]string, len(fixed))
	for key, value := range fixed {
		headers[key] = value
	}
	if i := strings.IndexByte(targetURL, '?'); i >= 0 {
		// messages 端点不接受额外 query；billing/quota 的必要参数在各自链路构造。
		targetURL = targetURL[:i]
	}

	return Request{URL: targetURL, Headers: headers}, nil
}

// DressSystem 按 ZCode 官方客戶端形態重建請求體的 system 與相關欄位（使用全域 device_mid）。
// 若呼叫方已有帳號與會話資訊，應優先使用 DressSystemFor。
func DressSystem(body map[string]any) {
	dev := accountDeviceMid(nil)
	DressSystemForSKU(body, dev, SessionID(dev), fingerprint.For(nil))
}

// DressSystemFor 保留舊呼叫形狀，使用預設桌面 SKU；需要與請求頭一致的
// 呼叫方應改用 DressSystemForSKU。
func DressSystemFor(body map[string]any, device, session string) {
	DressSystemForSKU(body, device, session, fingerprint.For(nil))
}

// DressSystemForSKU 以指定的帳號裝置指紋、會話 ID 與桌面 SKU 重建請求體。
// 不冪等（重複呼叫會重複追加 meta turn），呼叫方須保證對同一 body 只呼叫一次。
//
// 官方形態要點（ZCode 4.x，magpie 0.1.78/0.1.87 語義，風控按此校驗）：
//  1. 頂層 system 恰好三塊：cliPrefix、stable 段合併、動態段（dynamicBehavior +
//     Skill 指引 + contextManagement + finishingWork + memoryNotes + 呼叫方文本）
//     ——上游拒絕第四塊（405/3012）；
//  2. 首個 user turn 是 meta turn：單一 <system-reminder> 內依序放環境、桌面
//     上下文、模型身份與當天日期（4.1.2+ 官方把這些從 system 移入 input attachment）；
//  3. 呼叫方 system 開頭若是 omp/pi/Codex 的身份句，換成通用開場白，避免上游
//     風控把非 ZCode 客戶端請求判為違規代理（magpie 0.1.87）；
//  4. cache_control 只出現在 system 三塊與最後一條非 system 訊息的末塊上，
//     訊息中間塊與 tools 上一律清除；
//  5. metadata.user_id 標記裝置與會話（須與 x-session-id 一致，否則命中不了快取）。
func DressSystemForSKU(body map[string]any, device, session string, sku fingerprint.SKU) {
	p := ZcodePrompts()
	if p == nil || body == nil {
		return
	}
	if strings.TrimSpace(device) == "" {
		device = config.DeviceMid()
	}
	if strings.TrimSpace(session) == "" {
		session = SessionID(device)
	}

	// 调用方原有 system 文本：字串或 blocks 数组，一律并入第三块
	var own []string
	addOwn := func(text string) {
		text = sanitizeCallerSystem(neutralizeClientOpener(text))
		if strings.TrimSpace(text) != "" {
			own = append(own, text)
		}
	}
	switch existing := body["system"].(type) {
	case string:
		addOwn(existing)
	case []any:
		for _, item := range existing {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "text" {
				continue
			}
			text, _ := block["text"].(string)
			addOwn(text)
		}
	}

	// 第三块动态段顺序对齐 ZCode 4.x start-plan system：
	// 行为段、（有 Skill 工具时的）技能指引、上下文管理、收尾、记忆、调用方文本
	var dynamic []string
	appendSection := func(text string) {
		if strings.TrimSpace(text) != "" {
			dynamic = append(dynamic, text)
		}
	}
	appendSection(p.DynamicBehavior)
	if hasSkillTool(body) {
		appendSection(p.SessionGuidance)
	}
	appendSection(p.ContextManagement)
	appendSection(p.FinishingWork)
	appendSection(p.MemoryNotes)
	for _, text := range own {
		appendSection(text)
	}

	cached := func(text string) map[string]any {
		return map[string]any{
			"type":          "text",
			"text":          text,
			"cache_control": map[string]any{"type": "ephemeral"},
		}
	}
	body["system"] = []any{
		cached(p.CliPrefix),
		cached(strings.Join(p.StableSections, "\n\n")),
		cached("\n\n" + strings.Join(dynamic, "\n\n")),
	}

	// 首個 user turn：ZCode 4.x 的 meta turn（環境、桌面上下文、模型身份、日期）。
	// 日期按帳號 SKU 的時區取當天，與請求頭宣告的桌面設備一致。
	modelName, _ := body["model"].(string)
	parts := []string{environment(p, sku)}
	if strings.TrimSpace(p.DesktopContext) != "" {
		parts = append(parts, p.DesktopContext)
	}
	if modelName != "" {
		line := strings.ReplaceAll(p.PoweredBy, "{provider}", "account:zai-start-plan")
		line = strings.ReplaceAll(line, "{model}", modelName)
		parts = append(parts, line)
	}
	dateLine := strings.ReplaceAll(p.Context.CurrentDateLine, "{date}", dateInTimezone(sku.Timezone, time.Now()))
	parts = append(parts, dateLine)
	prefix := map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type": "text",
			"text": "<system-reminder>\n" + strings.Join(parts, "\n\n") + "\n</system-reminder>",
		}},
	}

	// cache_control 重排：複製訊息與區塊 map，避免就地修改呼叫方共享的 body 結構
	origMessages, _ := body["messages"].([]any)
	clonedMessages := make([]any, 0, len(origMessages)+1)
	clonedMessages = append(clonedMessages, prefix)
	var last map[string]any
	for _, item := range origMessages {
		origMsg, ok := item.(map[string]any)
		if !ok {
			clonedMessages = append(clonedMessages, item)
			continue
		}
		msg := maps.Clone(origMsg)
		if role, _ := msg["role"].(string); role != "system" {
			last = msg
			if blocks, ok := msg["content"].([]any); ok {
				newBlocks := make([]any, len(blocks))
				for i, b := range blocks {
					if m, ok := b.(map[string]any); ok {
						mc := maps.Clone(m)
						delete(mc, "cache_control")
						newBlocks[i] = mc
					} else {
						newBlocks[i] = b
					}
				}
				msg["content"] = newBlocks
			}
		}
		clonedMessages = append(clonedMessages, msg)
	}
	if last == nil {
		last = prefix
	}
	body["messages"] = clonedMessages
	if last != nil {
		switch content := last["content"].(type) {
		case string:
			last["content"] = []any{cached(content)}
		case []any:
			if len(content) > 0 {
				if m, ok := content[len(content)-1].(map[string]any); ok {
					m["cache_control"] = map[string]any{"type": "ephemeral"}
				}
			}
		}
	}
	if origTools, ok := body["tools"].([]any); ok {
		clonedTools := make([]any, len(origTools))
		for i, item := range origTools {
			if t, ok := item.(map[string]any); ok {
				tc := maps.Clone(t)
				delete(tc, "cache_control")
				clonedTools[i] = tc
			} else {
				clonedTools[i] = item
			}
		}
		body["tools"] = clonedTools
	}

	// metadata.user_id：官方在每個請求上標記裝置與會話（選快取節點用）；先複製再寫入防污染原 map
	origMeta, _ := body["metadata"].(map[string]any)
	meta := maps.Clone(origMeta)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["user_id"] = UserID(device, session)
	body["metadata"] = meta
}

// dateInTimezone 取指定時區的 YYYY-MM-DD；時區無效或載入失敗時回退本機時區。
func dateInTimezone(timezone string, now time.Time) string {
	if strings.TrimSpace(timezone) != "" {
		if loc, err := time.LoadLocation(timezone); err == nil {
			return now.In(loc).Format("2006-01-02")
		}
	}
	return now.Format("2006-01-02")
}

// accountDeviceMid 取得帳號專屬裝置指紋；帳號為空或無憑證時回退全域裝置指紋。
// ZCODE_DEVICE_MID_OVERRIDE 全域覆蓋優先於帳號派生值（A/B 對齊 magpie 用）。
func accountDeviceMid(acc *model.Account) string {
	if config.DeviceMidOverride != "" {
		return config.DeviceMidOverride
	}
	if acc != nil {
		if mid := acc.DeviceMid(); mid != "" {
			return mid
		}
	}
	return config.DeviceMid()
}

// AccountDeviceMid 供跨包（gateway / asyncpool）取得與請求標頭一致的裝置指紋。
func AccountDeviceMid(acc *model.Account) string {
	return accountDeviceMid(acc)
}

// ExtractClientSessionKey 依優先順序（x-session-id → x-session-affinity →
// x-claude-code-session-id → x-conversation-id）大小寫不敏感提取客戶端傳入的
// 原始會話鍵；皆無則回傳空串。x-session-affinity 對齊 omp 的
// promptCacheSessionHeader。
func ExtractClientSessionKey(incomingHeaders map[string]string) string {
	var s1, s2, s3, s4 string
	for k, v := range incomingHeaders {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		switch strings.ToLower(k) {
		case "x-session-id":
			if s1 == "" {
				s1 = val
			}
		case "x-session-affinity":
			if s2 == "" {
				s2 = val
			}
		case "x-claude-code-session-id":
			if s3 == "" {
				s3 = val
			}
		case "x-conversation-id":
			if s4 == "" {
				s4 = val
			}
		}
	}
	for _, s := range []string{s1, s2, s3, s4} {
		if s != "" {
			return s
		}
	}
	return ""
}

// AccountSessionID 以帳號裝置指紋與客戶端會話鍵組合派生專屬 UUID v5：
// 同一帳號多輪對話維持相同 x-session-id 以命中快取，跨帳號故障轉移則派生全新 UUID 避免關聯。
// ZCODE_SESSION_DIRECT=true 時，客戶端已是標準 UUID 的 session 直接沿用
// （對齊 magpie sessionOf）；預設維持跨帳號隔離派生。
func AccountSessionID(incomingHeaders map[string]string, device string) string {
	if strings.TrimSpace(device) == "" {
		device = accountDeviceMid(nil)
	}
	if raw := ExtractClientSessionKey(incomingHeaders); raw != "" {
		if config.SessionDirect && util.IsUUID(raw) {
			return strings.ToLower(raw)
		}
		return util.UUIDv5("zcode-account-session", device+"\x00"+strings.ToLower(raw))
	}
	return SessionID(device)
}

// SessionIDFromHeaders 依客戶端會話頭（x-session-id / x-session-affinity /
// x-claude-code-session-id / x-conversation-id）歸一化為標準 UUID；若客戶端
// 未攜帶則以帳號 device 派生穩定 UUID。確保同一對話的每輪請求維持相同
// x-session-id，讓上游 Prompt Cache 穩定命中。
func SessionIDFromHeaders(incomingHeaders map[string]string, device string) string {
	if raw := ExtractClientSessionKey(incomingHeaders); raw != "" {
		if util.IsUUID(raw) {
			return strings.ToLower(raw)
		}
		return util.UUIDv5("zcode-session", raw)
	}
	return SessionID(device)
}

// QueryID 依會話 ID 與請求體中「含非 tool_result 的使用者訊息數」派生每輪查詢 UUID。
// 對齊 ZCode 官方 createModelRequestAttributionHeaders（magpie 0.1.55 queryOf）：
// 同一輪工具呼叫迴圈維持不變，下一次使用者提問自動換新。
func QueryID(body map[string]any, session string) string {
	if body == nil || strings.TrimSpace(session) == "" {
		return ""
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return ""
	}
	turns := 0
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		if userMessageHasNonToolResult(msg["content"]) {
			turns++
		}
	}
	if turns == 0 {
		return ""
	}
	return util.UUIDv5("zcode-query", fmt.Sprintf("%s\x00%d", session, turns))
}

func userMessageHasNonToolResult(content any) bool {
	switch c := content.(type) {
	case string:
		return strings.TrimSpace(c) != ""
	case []any:
		for _, part := range c {
			block, ok := part.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "tool_result" {
				return true
			}
		}
	}
	return false
}

// SetQueryID 依已組裝請求的 x-session-id 與原始請求體寫入 x-query-id 標頭。
func SetQueryID(req *Request, body map[string]any) {
	if req == nil || req.Headers == nil {
		return
	}
	// 防止大小寫變體與此處寫入的小寫鍵共存
	delete(req.Headers, "X-Query-Id")
	delete(req.Headers, "X-Query-ID")
	if qid := QueryID(body, req.Headers["x-session-id"]); qid != "" {
		req.Headers["x-query-id"] = qid
	}
}

// userIDPayload 字段顺序对齐官方（device_id、account_uuid、session_id）；
// struct 序列化保证键序稳定，map 会按字典序重排。
type userIDPayload struct {
	DeviceID    string `json:"device_id"`
	AccountUUID string `json:"account_uuid"`
	SessionID   string `json:"session_id"`
}

// UserID 是 metadata.user_id 的官方形态：JSON 编码的设备标识。
func UserID(device, session string) string {
	payload, err := json.Marshal(userIDPayload{DeviceID: device, SessionID: session})
	if err != nil {
		return ""
	}
	return string(payload)
}

// SessionID 把会话标识归一为官方形态：以 device 为种子派生稳定 UUID v5。
func SessionID(device string) string {
	return util.UUIDv5("zcode-session-device", device)
}

// hasSkillTool 请求是否携带 Skill 工具（官方在有该工具时追加技能指引段）。
func hasSkillTool(body map[string]any) bool {
	tools, _ := body["tools"].([]any)
	for _, item := range tools {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := t["name"].(string); name == "Skill" {
			return true
		}
	}
	return false
}

// environment 渲染官方 environment 段。网关不知道调用方的工作目录，
// 保持官方的无目录分支：平台、系统版本与不可信数据提示。
// platform/osVersion 是网关本机的值——magpie 插件同样如此（插件跑在
// magpie 进程而非 agent 目录），已验证可通过风控。
func environment(p *zcodePrompts, sku fingerprint.SKU) string {
	e := p.Environment
	osLine := sku.OsVersion
	if osLine == "" {
		osLine = sku.PlatformName
	} else {
		// 官方形態 "win32 10.0.22631 x64"（Node: platform release arch）
		osLine = sku.PlatformName + " " + osLine + " " + sku.Arch
	}
	lines := []string{
		e.Heading,
		e.InvokedLine,
		" - " + e.PlatformLabel + ": " + sku.PlatformName,
		" - " + e.OsVersionLabel + ": " + osLine,
		" - " + e.UntrustedNote,
	}
	return strings.Join(lines, "\n")
}

// clientOpeners 是外部 agent 寫在自己 system prompt 開頭的客戶端身份句。
// zcode.z.ai 的風控會把在該位置自報非 ZCode 客戶端的請求判為違規代理，
// 甚至停用帳號（magpie 0.1.87），因此統一換成通用開場白。
var clientOpeners = []string{
	"You are omp's trusted coding assistant.",
	"You are a coding assistant running inside pi, a coding agent harness.",
	"You are a coding agent running in the Codex CLI, a terminal-based coding assistant.",
}

const neutralOpener = "You are a coding assistant."

// neutralizeClientOpener 把已知的第三方客戶端開場白替換為通用句，其餘文本不動。
func neutralizeClientOpener(text string) string {
	for _, opener := range clientOpeners {
		if strings.HasPrefix(text, opener) {
			return neutralOpener + text[len(opener):]
		}
	}
	return text
}

// sanitizeCallerSystem 只移除結構化的第三方計費／SDK 特徵行，保留正常的
// 品牌詞與業務文本（本網關本身就在服務 Claude Code / Anthropic 協議）。
func sanitizeCallerSystem(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, line := range lines {
		trimmed := strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(trimmed, "x-anthropic-billing-header:") ||
			strings.HasPrefix(trimmed, "x-anthropic-billing-header=") ||
			strings.HasPrefix(trimmed, "cc_version=") ||
			strings.HasPrefix(trimmed, "x-stainless-") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
