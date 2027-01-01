// 响应转换单测：非流式 JSON、stop_reason/usage 映射、流式事件序列。
package openai

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// responseFixture 上游 Anthropic Messages 非流式响应夹具（顶层形态）。
const responseFixture = `{
	"id": "msg_01",
	"type": "message",
	"role": "assistant",
	"model": "GLM-5.3",
	"stop_reason": "end_turn",
	"usage": {"input_tokens": 10, "output_tokens": 5,
		"cache_read_input_tokens": 3, "cache_creation_input_tokens": 2},
	"content": [{"type": "text", "text": "你好"}]
}`

func TestConvertResponseText(t *testing.T) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(responseFixture), &payload); err != nil {
		t.Fatal(err)
	}
	out := ConvertResponse(payload)
	if out == nil {
		t.Fatal("转换不应为 nil")
	}
	if out["id"] != "chatcmpl-msg_01" {
		t.Fatalf("id 应带 chatcmpl- 前缀: %v", out["id"])
	}
	if out["object"] != "chat.completion" || out["model"] != "GLM-5.3" {
		t.Fatalf("object/model 不符: %v", out)
	}
	choices := out["choices"].([]any)
	choice := choices[0].(map[string]any)
	msg := choice["message"].(map[string]any)
	if msg["role"] != "assistant" || msg["content"] != "你好" {
		t.Fatalf("message 不符: %v", msg)
	}
	if choice["finish_reason"] != "stop" {
		t.Fatalf("end_turn 应映射为 stop: %v", choice["finish_reason"])
	}
	if _, ok := choice["tool_calls"]; ok {
		t.Fatal("纯文本不应有 tool_calls")
	}
}

func TestConvertResponseToolUse(t *testing.T) {
	payload := map[string]any{
		"id": "msg_02", "model": "GLM-5.3", "stop_reason": "tool_use",
		"role":  "assistant",
		"usage": map[string]any{"input_tokens": 8, "output_tokens": 4},
		"content": []any{
			map[string]any{"type": "tool_use", "id": "call_9", "name": "get_weather",
				"input": map[string]any{"city": "北京"}},
		},
	}
	out := ConvertResponse(payload)
	choice := out["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("tool_use 应映射为 tool_calls: %v", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != nil {
		t.Fatalf("仅工具调用时 content 应为 null: %v", msg["content"])
	}
	want := mustJSON(t, `[{"id":"call_9","type":"function",
		"function":{"name":"get_weather","arguments":"{\"city\":\"北京\"}"}}]`)
	if !reflect.DeepEqual(msg["tool_calls"], want) {
		t.Fatalf("tool_use 应转为 tool_calls: %v", msg["tool_calls"])
	}
}

func TestConvertResponseForwardsThinking(t *testing.T) {
	out := ConvertResponse(map[string]any{
		"id": "msg_think", "model": "GLM-5.4", "stop_reason": "end_turn",
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 20},
		"content": []any{
			map[string]any{"type": "thinking", "thinking": "先想"},
			map[string]any{"type": "thinking", "thinking": "再想"},
			map[string]any{"type": "text", "text": "回答"},
		},
	})
	if out == nil {
		t.Fatal("转换不应为 nil")
	}
	msg := out["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "回答" {
		t.Fatalf("text block 应仍为 content: %v", msg)
	}
	if msg["reasoning_content"] != "先想再想" {
		t.Fatalf("thinking blocks 应拼接为 reasoning_content: %v", msg)
	}
}

func TestStopReasonMappings(t *testing.T) {
	cases := map[string]string{
		"end_turn":      "stop",
		"stop_sequence": "stop",
		"max_tokens":    "length",
		"tool_use":      "tool_calls",
		"refusal":       "content_filter",
		"pause_turn":    "stop", // 未列出值按 stop 处理
	}
	for in, want := range cases {
		if got := mapStopReason(in); got != want {
			t.Fatalf("mapStopReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUsageMappingSumsCacheIntoPrompt(t *testing.T) {
	// prompt_tokens = input + cache_read + cache_creation；缓存细节进 details
	usage := mapUsage(map[string]any{
		"input_tokens":                float64(10),
		"output_tokens":               float64(5),
		"cache_read_input_tokens":     float64(3),
		"cache_creation_input_tokens": float64(2),
	})
	if usage["prompt_tokens"] != float64(15) {
		t.Fatalf("prompt_tokens 应含缓存两系: %v", usage["prompt_tokens"])
	}
	if usage["completion_tokens"] != float64(5) {
		t.Fatalf("completion_tokens 应为 output: %v", usage["completion_tokens"])
	}
	if usage["total_tokens"] != float64(20) {
		t.Fatalf("total_tokens 应为和: %v", usage["total_tokens"])
	}
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	if details["cached_tokens"] != float64(3) {
		t.Fatalf("cached_tokens 应为 cache_read: %v", details)
	}
}

// streamEvents 上游 Anthropic SSE 流夹具：文本 + 一次工具调用 + usage。
const streamEvents = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"GLM-5.3","usage":{"input_tokens":10,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}

event: ping
data: {"type":"ping"}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"，世界"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"get_weather","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"北京\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}

event: message_stop
data: {"type":"message_stop"}

`

// runStream 重编码并解析出 chunk 序列。
func runStream(t *testing.T, includeUsage bool) []map[string]any {
	t.Helper()
	var chunks []map[string]any
	err := reencodeSSE(strings.NewReader(streamEvents), includeUsage, func(event string) error {
		if event == "data: [DONE]\n\n" {
			return nil // 终止标记单独测（TestStreamTerminatesWithDONE）
		}
		if !strings.HasPrefix(event, "data: ") {
			t.Fatalf("chunk 应为 data: 行: %q", event)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(event, "data: ")), &m); err != nil {
			t.Fatalf("chunk JSON 非法: %v (%q)", err, event)
		}
		chunks = append(chunks, m)
		return nil
	})
	if err != nil {
		t.Fatalf("重编码失败: %v", err)
	}
	return chunks
}

func TestStreamReencodeSequence(t *testing.T) {
	// 事件序列：首 chunk role → 文本增量 ×2 → tool_calls delta（id/name）→
	// arguments 增量 ×2 → finish_reason 终止 → [DONE]
	chunks := runStream(t, false)
	if len(chunks) != 7 {
		t.Fatalf("应有 7 个 chunk（含 [DONE] 前全部数据 chunk）: %d", len(chunks))
	}
	for _, c := range chunks {
		if c["id"] != "chatcmpl-msg_1" || c["object"] != "chat.completion.chunk" {
			t.Fatalf("chunk id/object 不符: %v", c)
		}
		if c["model"] != "GLM-5.3" {
			t.Fatalf("chunk model 不符: %v", c)
		}
	}

	first := chunks[0]["choices"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(first["delta"], map[string]any{"role": "assistant", "content": ""}) {
		t.Fatalf("首 chunk 应带 role: %v", first["delta"])
	}

	text := ""
	for i := 1; i <= 2; i++ {
		choice := chunks[i]["choices"].([]any)[0].(map[string]any)
		delta := choice["delta"].(map[string]any)
		if s, ok := delta["content"].(string); ok {
			text += s
		} else {
			t.Fatalf("chunk %d 应为 content 增量: %v", i, delta)
		}
	}
	if text != "你好，世界" {
		t.Fatalf("文本增量拼接不符: %q", text)
	}

	// 工具调用开始 chunk：id/name + 空 arguments
	toolStart := chunks[3]["choices"].([]any)[0].(map[string]any)
	delta := toolStart["delta"].(map[string]any)
	call, ok := delta["tool_calls"].([]any)[0].(map[string]any)
	if !ok {
		t.Fatalf("chunk 3 应为 tool_calls delta: %v", delta)
	}
	if call["index"] != float64(0) || call["id"] != "call_1" || call["type"] != "function" {
		t.Fatalf("tool_calls 开始 delta 不符: %v", call)
	}
	fn := call["function"].(map[string]any)
	if fn["name"] != "get_weather" || fn["arguments"] != "" {
		t.Fatalf("function 名称/初始 arguments 不符: %v", fn)
	}

	// arguments 增量 ×2
	args := ""
	for i := 4; i <= 5; i++ {
		choice := chunks[i]["choices"].([]any)[0].(map[string]any)
		one := choice["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
		if one["index"] != float64(0) {
			t.Fatalf("arguments 增量 index 应为 0: %v", one)
		}
		if fn, ok := one["function"].(map[string]any); ok {
			if _, hasID := one["id"]; hasID {
				t.Fatalf("arguments 增量不应重复 id: %v", one)
			}
			args += fn["arguments"].(string)
		} else {
			t.Fatalf("chunk %d 应为 arguments 增量: %v", i, one)
		}
	}
	if args != `{"city":"北京"}` {
		t.Fatalf("arguments 增量拼接不符: %q", args)
	}

	// 终止 chunk：finish_reason=tool_calls、空 delta
	last := chunks[6]["choices"].([]any)[0].(map[string]any)
	if last["finish_reason"] != "tool_calls" {
		t.Fatalf("终止 chunk finish_reason 不符: %v", last["finish_reason"])
	}
	if !reflect.DeepEqual(last["delta"], map[string]any{}) {
		t.Fatalf("终止 chunk delta 应为空对象: %v", last["delta"])
	}
}

func TestStreamTerminatesWithDONE(t *testing.T) {
	var tail []string
	err := reencodeSSE(strings.NewReader(streamEvents), false, func(event string) error {
		tail = append(tail, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(tail); n == 0 || tail[n-1] != "data: [DONE]\n\n" {
		t.Fatalf("流应以 data: [DONE] 收尾: %v", tail)
	}
}

func TestStreamIncludeUsageAppendsChunk(t *testing.T) {
	chunks := runStream(t, true)
	if len(chunks) != 8 {
		t.Fatalf("include_usage 应多一个 chunk: %d", len(chunks))
	}
	usageChunk := chunks[len(chunks)-1]
	if arr := usageChunk["choices"].([]any); len(arr) != 0 {
		t.Fatalf("usage chunk choices 应为空数组: %v", usageChunk)
	}
	usage := usageChunk["usage"].(map[string]any)
	// input 10 + cache_read 3 + cache_creation 2 = 15
	if usage["prompt_tokens"] != float64(15) {
		t.Fatalf("usage chunk prompt_tokens 不符: %v", usage)
	}
	// output 取 message_delta 的 7
	if usage["completion_tokens"] != float64(7) {
		t.Fatalf("usage chunk completion_tokens 不符: %v", usage)
	}
}

func TestStreamPingDroppedAndThinkingForwarded(t *testing.T) {
	// ping 仍丢弃；thinking_delta 转成 reasoning_content 增量，不再静默丢弃。
	feed := `event: message_start
data: {"type":"message_start","message":{"id":"m","model":"GLM-5.3","usage":{}}}

event: ping
data: {"type":"ping"}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"嗯"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

event: message_stop
data: {"type":"message_stop"}

`
	var calls int
	var chunks []map[string]any
	var last string
	if err := reencodeSSE(strings.NewReader(feed), false, func(event string) error {
		calls++
		last = event
		if event == "data: [DONE]\n\n" {
			return nil
		}
		if !strings.HasPrefix(event, "data: ") {
			t.Fatalf("chunk 应为 data: 行: %q", event)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(event, "data: ")), &m); err != nil {
			return err
		}
		chunks = append(chunks, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 4 { // 首 chunk + thinking chunk + finish chunk + [DONE]；ping 不产生 chunk
		t.Fatalf("实际回调数 %d，应为 4（ping 丢弃、thinking 保留）", calls)
	}
	if last != "data: [DONE]\n\n" {
		t.Fatalf("流应以 [DONE] 收尾: %q", last)
	}
	if len(chunks) != 3 {
		t.Fatalf("数据 chunk 应为 3 个，实际 %d", len(chunks))
	}
	delta := chunks[1]["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	if delta["reasoning_content"] != "嗯" || delta["reasoning"] != "嗯" {
		t.Fatalf("thinking_delta 应同时转为 reasoning_content 与 reasoning: %v", delta)
	}
	if _, ok := delta["content"]; ok {
		t.Fatalf("thinking chunk 不应带 content: %v", delta)
	}
}

func TestConvertResponseRejectsMissingContent(t *testing.T) {
	// 缺 id 或 content（错误包装形态）应返回 nil
	if got := ConvertResponse(map[string]any{"id": "x"}); got != nil {
		t.Fatalf("缺 content 应返回 nil: %v", got)
	}
	if got := ConvertResponse(map[string]any{
		"id": "y", "content": []any{map[string]any{"type": "text", "text": "hi"}},
	}); got == nil {
		t.Fatal("正常形态不应返回 nil")
	}
}

// TestMergeUsageTakesMaxForNumericKeys 合并两段 usage 时数值键取最大。
//
// message_start 带 input 系字段、message_delta 带 output 系字段，但上游可能
// 在 message_delta 里重复携带 input 键（例如 input_tokens: 0）。直接覆盖会
// 把真实输入量归零，客户端计费与上下文统计随之出错。
func TestMergeUsageTakesMaxForNumericKeys(t *testing.T) {
	got := mergeUsage(
		map[string]any{"input_tokens": float64(100), "cache_read_input_tokens": float64(50)},
		map[string]any{"input_tokens": float64(0), "output_tokens": float64(7)},
	)
	if got["prompt_tokens"] != float64(150) {
		t.Fatalf("input 不应被 0 覆盖: %v", got["prompt_tokens"])
	}
	if got["completion_tokens"] != float64(7) {
		t.Fatalf("output 应取到: %v", got["completion_tokens"])
	}
}

// TestStreamErrorEventIsFlat 上游 error 事件必须压平为 OpenAI 形态，
// 否则客户端读 error.message 得到 null。
func TestStreamErrorEventIsFlat(t *testing.T) {
	flat := openAIErrorObject(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "overloaded_error", "message": "上游过载"},
	})
	if flat["message"] != "上游过载" || flat["type"] != "overloaded_error" {
		t.Fatalf("应压平为 OpenAI 形态: %v", flat)
	}
	if _, nested := flat["error"]; nested {
		t.Fatalf("不应保留嵌套 error: %v", flat)
	}
}

func TestSSEDispatchFallsBackToPayloadType(t *testing.T) {
	// 上游或代理省略 event: 行時，應自動從 data JSON 的 type 欄位分發事件
	feed := strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"msg_notype","model":"GLM-5.3","usage":{"input_tokens":3}}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"哈囉"}}`,
		``,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		``,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var chunks []string
	if err := reencodeSSE(strings.NewReader(feed), false, func(ev string) error {
		chunks = append(chunks, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(chunks, "")
	if !strings.Contains(joined, `"id":"chatcmpl-msg_notype"`) ||
		!strings.Contains(joined, `"content":"哈囉"`) ||
		!strings.Contains(joined, "data: [DONE]") {
		t.Fatalf("省略 event: 行時仍應完整重編碼事件，實際輸出: %s", joined)
	}
}

func TestMapStopReason_NilInput(t *testing.T) {
	// 非串流路徑：nil/空字串必須回傳 "stop"（OpenAI 契約要求 finish_reason 為字串）
	if got := mapStopReason(nil); got != "stop" {
		t.Fatalf("mapStopReason(nil) 應回傳 \"stop\"，實際: %#v", got)
	}
	if got := mapStopReason(""); got != "stop" {
		t.Fatalf("mapStopReason(\"\") 應回傳 \"stop\"，實際: %#v", got)
	}
	if got := mapStopReason("end_turn"); got != "stop" {
		t.Fatalf("mapStopReason(\"end_turn\") 應回傳 \"stop\"，實際: %#v", got)
	}
	if got := mapStopReason("max_tokens"); got != "length" {
		t.Fatalf("mapStopReason(\"max_tokens\") 應回傳 \"length\"，實際: %#v", got)
	}
	if got := mapStopReason("tool_use"); got != "tool_calls" {
		t.Fatalf("mapStopReason(\"tool_use\") 應回傳 \"tool_calls\"，實際: %#v", got)
	}
}

func TestConvertResponse_FinishReasonIsString(t *testing.T) {
	payload := map[string]any{
		"id":    "msg_test",
		"model": "GLM-5.4",
		"content": []any{
			map[string]any{"type": "text", "text": "hello"},
		},
		"stop_reason": nil,
		"usage": map[string]any{
			"input_tokens":  float64(10),
			"output_tokens": float64(5),
		},
	}
	out := ConvertResponse(payload)
	if out == nil {
		t.Fatal("ConvertResponse 不應回傳 nil")
	}
	choice := out["choices"].([]any)[0].(map[string]any)
	if fr, ok := choice["finish_reason"].(string); !ok || fr != "stop" {
		t.Fatalf("非串流缺 stop_reason 時 finish_reason 應為字串 \"stop\"，實際: %#v", choice["finish_reason"])
	}

	// 串流路徑：message_delta 缺或空 stop_reason 時 chunk 的 finish_reason 必須保持 null
	feed := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"m_nil_sr","model":"GLM-5.4","usage":{"input_tokens":1}}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":null},"usage":{"output_tokens":2}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":""},"usage":{"output_tokens":3}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	var chunks []map[string]any
	if err := reencodeSSE(strings.NewReader(feed), false, func(ev string) error {
		trimmed := strings.TrimSpace(strings.TrimPrefix(ev, "data: "))
		if trimmed == "[DONE]" {
			return nil
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			return err
		}
		chunks = append(chunks, obj)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 3 {
		t.Fatalf("應產出 3 個 chunk，實際 %d", len(chunks))
	}
	for _, idx := range []int{1, 2} {
		c := chunks[idx]["choices"].([]any)[0].(map[string]any)
		if c["finish_reason"] != nil {
			t.Fatalf("串流 message_delta 缺/空 stop_reason 時 finish_reason 應為 nil，實際: %#v", c["finish_reason"])
		}
	}
}
