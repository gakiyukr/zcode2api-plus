package gateway

import "testing"

func TestNormalizeEffort(t *testing.T) {
	cases := []struct {
		model string
		in    string
		want  string
	}{
		{"GLM-5.4", "medium", "high"},
		{"GLM-5.3-flash", "medium", "high"},
		{"GLM-5.3-flash", "none", "low"},
		{"GLM-5.3-flash", "disabled", "low"},
		{"GLM-5.3", "none", "none"}, // 非 Flash 不猜測
		{"GLM-5.4", "low", "low"},
		{"GLM-5.4", "max", "max"},
		{"GLM-5.4", "unexpected", "unexpected"},
		{"gpt-5", "medium", "medium"}, // 非 GLM 不動
	}
	for _, tc := range cases {
		if got := NormalizeEffort(tc.model, tc.in); got != tc.want {
			t.Fatalf("NormalizeEffort(%q, %q)=%q, want %q", tc.model, tc.in, got, tc.want)
		}
	}
}

func TestNormalizeThinkingFlashDisabled(t *testing.T) {
	body := map[string]any{
		"model":    "glm-5.3-flash",
		"thinking": map[string]any{"type": "disabled"},
	}
	NormalizeBodyFor(body, false, "", "")
	if _, ok := body["thinking"]; ok {
		t.Fatalf("Flash 關閉思考應移除 thinking: %v", body)
	}
	output, ok := body["output_config"].(map[string]any)
	if !ok {
		t.Fatalf("應補 output_config: %v", body)
	}
	if output["effort"] != "low" {
		t.Fatalf("Flash 關閉思考應歸一為 low: %v", output)
	}
}

func TestNormalizeThinkingMedium(t *testing.T) {
	body := map[string]any{
		"model":         "GLM-5.4",
		"output_config": map[string]any{"effort": "medium"},
	}
	NormalizeBodyFor(body, false, "", "")
	output := body["output_config"].(map[string]any)
	if output["effort"] != "high" {
		t.Fatalf("medium 應映射為 high: %v", output)
	}
}

func TestNormalizeThinkingNonFlashDisabledUnchanged(t *testing.T) {
	thinking := map[string]any{"type": "disabled"}
	body := map[string]any{"model": "GLM-5.3", "thinking": thinking}
	NormalizeBodyFor(body, false, "", "")
	if body["thinking"] == nil {
		t.Fatal("非 Flash 的 thinking 不應被移除")
	}
	if _, ok := body["output_config"]; ok {
		t.Fatal("非 Flash 不應注入 output_config")
	}
}

func TestBuildReasoningFieldsPairsBudget(t *testing.T) {
	cases := []struct {
		effort   string
		max      int
		wantEff  string
		wantBudg int
		noThink  bool
	}{
		{"low", 131072, "low", 8000, false},
		{"medium", 131072, "high", 16000, false},
		{"xhigh", 131072, "max", 32000, false},
		{"max", 8192, "max", 8191, false},
		{"max", 1024, "max", 1023, true},
	}
	for _, tc := range cases {
		thinking, output := BuildReasoningFields("GLM-5.4", tc.effort, tc.max)
		if output == nil || output["effort"] != tc.wantEff {
			t.Fatalf("effort=%s max=%d: output_config=%v", tc.effort, tc.max, output)
		}
		if tc.noThink {
			if thinking != nil {
				t.Fatalf("effort=%s max=%d: 不應發 thinking: %v", tc.effort, tc.max, thinking)
			}
			continue
		}
		if thinking == nil || thinking["type"] != "enabled" || thinking["budget_tokens"] != tc.wantBudg {
			t.Fatalf("effort=%s max=%d: thinking=%v", tc.effort, tc.max, thinking)
		}
	}
	if _, out := BuildReasoningFields("gpt-5", "max", 131072); out != nil {
		t.Fatalf("非 GLM 模型不應注入 output_config: %v", out)
	}
}

func TestDefaultEffortFor(t *testing.T) {
	if got := DefaultEffortFor("GLM-5.4"); got != "max" {
		t.Fatalf("GLM-5.4 預設 effort 應為 max: %q", got)
	}
	if got := DefaultEffortFor("gpt-5"); got != "" {
		t.Fatalf("非 GLM-5.3/5.4 不應有預設 effort: %q", got)
	}
}

func TestParseBudgetTokensAndInferEffort(t *testing.T) {
	if got := ParseBudgetTokens(map[string]any{"budget_tokens": float64(4096)}); got != 4096 {
		t.Fatalf("ParseBudgetTokens=%d", got)
	}
	if eff, budget := ThinkingBudgetFromTokens(512); eff != "low" || budget != MinThinkingBudget {
		t.Fatalf("過低預算應墊高: %s %d", eff, budget)
	}
	if eff, budget := ThinkingBudgetFromTokens(12000); eff != "high" || budget != 12000 {
		t.Fatalf("中預算應對應 high: %s %d", eff, budget)
	}
}

func TestPairReasoningClearThinking(t *testing.T) {
	body := map[string]any{
		"model":         "GLM-5.4",
		"max_tokens":    float64(131072),
		"output_config": map[string]any{"effort": "low"},
		"thinking":      map[string]any{"type": "enabled", "clear_thinking": true},
	}
	PairReasoning(body, "low", 131072)
	th := body["thinking"].(map[string]any)
	if th["budget_tokens"] != 8000 || th["clear_thinking"] != true {
		t.Fatalf("clear_thinking 未透傳: %v", th)
	}
}
