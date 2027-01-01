package gateway

import (
	"strconv"
	"strings"

	"zcode2api/internal/config"
)

// NormalizeEffort 將 OpenAI / Responses 的思考強度映射為 ZCode 上游接受的檔位。
//
// 上游 GLM-5.3 / GLM-5.4 只認 low / high / max；OpenAI 客戶端常送 medium/xhigh，
// 直接透傳會以 400 拒絕。此函式只對 GLM 系列生效，未知模型或未知值保持原樣，
// 避免把其他上游的語義一併改寫。
func NormalizeEffort(modelName, effort string) string {
	e := strings.ToLower(strings.TrimSpace(effort))
	if e == "" || !isGLMModel(modelName) {
		return effort
	}
	switch e {
	case "medium":
		// GLM 沒有 medium 檔位；medium 的語義最接近 high。
		return "high"
	case "xhigh", "ultra", "max":
		return "max"
	case "minimal", "light", "none", "off", "disabled":
		// Flash 強制思考：客戶端關閉思考會讓上游 400，就近歸一為最低檔。
		// 非 Flash 模型不猜測，保留原值交由上游判定。
		if IsFlashModel(modelName) {
			return "low"
		}
		return effort
	case "low", "high":
		return e
	default:
		return effort
	}
}

// IsReasoningModel 判斷是否為 GLM-5.3 / GLM-5.4 三檔思考模型族
// （含 -flash 後綴；排除 glm-5.1/5.2 與其他 GLM 版本）。
func IsReasoningModel(modelName string) bool {
	s := strings.ToLower(strings.TrimSpace(modelName))
	return strings.Contains(s, "glm-5.3") || strings.Contains(s, "glm-5.4")
}

// ThinkingBudget 回報 ZCode 型錄與指定 effort 配對的 thinking.budget_tokens。
// 只送 output_config.effort 而缺少 budget_tokens 會讓上游思考接近零；
// MinThinkingBudget 是最小可用預算；低於此值上游會塌回近乎不思考。
const MinThinkingBudget = 1024

// MaxOutputTokens 是 GLM-5.3/5.4 的上游最大輸出上限（128K）。
const MaxOutputTokens = 131072

func ThinkingBudget(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "low":
		return 8000
	case "high":
		return 16000
	case "max":
		return 32000
	default:
		return 0
	}
}

// ThinkingBudgetFromTokens 依客戶端明確給定的 budget_tokens 反推最接近的
// ZCode 思考檔位，並把低於 MinThinkingBudget 的值墊高到可用性下界。
func ThinkingBudgetFromTokens(budget int) (effort string, clamped int) {
	if budget < MinThinkingBudget {
		budget = MinThinkingBudget
	}
	switch {
	case budget <= 8000:
		return "low", budget
	case budget <= 16000:
		return "high", budget
	default:
		return "max", budget
	}
}

// DefaultEffortFor 回報未指定 effort 時使用的預設檔位；ZCODE_DEFAULT_EFFORT
// 設為 off/none/disabled 時回傳空串（不注入預設思考模板）。
func DefaultEffortFor(modelName string) string {
	if !IsReasoningModel(modelName) {
		return ""
	}
	cfg := strings.ToLower(strings.TrimSpace(config.DefaultEffort))
	switch cfg {
	case "off", "none", "disabled":
		return ""
	case "low", "high", "max":
		return cfg
	default:
		return "max"
	}
}

// BuildReasoningFields 為 GLM-5.3/5.4 建立成對的 thinking 與 output_config。
// budget_tokens 會受限於 max_tokens-1（Anthropic 要求 budget < max_tokens），
// 若 max_tokens 過小而無法容納最小預算則不發 thinking，避免上游 400。
func BuildReasoningFields(modelName, effort string, maxTokens int) (thinking map[string]any, outputConfig map[string]any) {
	normalized := NormalizeEffort(modelName, effort)
	if !IsReasoningModel(modelName) {
		return nil, nil
	}
	budget := ThinkingBudget(normalized)
	if budget <= 0 {
		return nil, nil
	}
	outputConfig = map[string]any{"effort": normalized}
	if maxTokens > 0 && budget >= maxTokens {
		budget = maxTokens - 1
	}
	if budget < MinThinkingBudget {
		return nil, outputConfig
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}, outputConfig
}

// PairReasoning 為請求體寫入成對的 output_config.effort 與 thinking.budget_tokens，
// 保留客戶端的 max_tokens 不變（budget_tokens 受限於 max_tokens-1，避免上游 400）。
func PairReasoning(body map[string]any, effort string, maxTokens int) {
	modelName, _ := body["model"].(string)
	normalized := NormalizeEffort(modelName, effort)
	if !IsReasoningModel(modelName) {
		return
	}
	budget := ThinkingBudget(normalized)
	if budget <= 0 {
		return
	}
	if maxTokens > 0 && budget >= maxTokens {
		budget = maxTokens - 1
	}
	if budget < MinThinkingBudget {
		return
	}
	thinking := map[string]any{"type": "enabled", "budget_tokens": budget}
	// GLM-5.4 支援 thinking.clear_thinking 控制是否清空前序思考鏈；
	// 客戶端明確給定或 ZCODE_THINKING_CLEAR 覆蓋時一併透傳。
	if orig, ok := body["thinking"].(map[string]any); ok {
		if clear, ok := orig["clear_thinking"].(bool); ok {
			thinking["clear_thinking"] = clear
		}
	}
	switch strings.ToLower(config.ThinkingClear) {
	case "true", "1", "always":
		thinking["clear_thinking"] = true
	case "false", "0", "never":
		delete(thinking, "clear_thinking")
	}
	body["output_config"] = map[string]any{"effort": normalized}
	body["thinking"] = thinking
}

// ParseBudgetTokens 從 Anthropic 形態的 thinking 物件解析 budget_tokens。
func ParseBudgetTokens(thinking map[string]any) int {
	if thinking == nil {
		return 0
	}
	switch v := thinking["budget_tokens"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case jsonNumber:
		n, err := strconv.Atoi(v.String())
		if err == nil {
			return n
		}
	}
	return 0
}

// jsonNumber 僅用於相容 json.Number 型別而無需引入 encoding/json 依賴。
type jsonNumber interface{ String() string }

// IsFlashModel 判斷是否為強制思考的 Flash 模型。
// 上游沒有提供能力位，只能依模型名（含 provider 前綴與大小寫差異）。
func IsFlashModel(modelName string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(modelName)), "flash")
}

// SupportsEffort 回報模型是否使用上游 GLM 的思考檔位；非 GLM 模型不透傳
// output_config，避免把 GLM 專屬參數送到其他上游。
func SupportsEffort(modelName string) bool {
	return isGLMModel(modelName)
}

func isGLMModel(modelName string) bool {
	return strings.Contains(strings.ToLower(modelName), "glm")
}
