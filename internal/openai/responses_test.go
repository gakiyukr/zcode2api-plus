// /v1/responses 测试：请求转换、响应转换、流式重编码、previous_response_id 400、
// 以及复用 fixture 的端到端链路。
package openai

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestResponsesConvertStringInput(t *testing.T) {
	got, err := ConvertResponsesRequest(map[string]any{
		"model":             "glm-5.3-flash",
		"instructions":      "你是助手",
		"input":             "你好",
		"max_output_tokens": float64(512),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"] != float64(512) {
		t.Fatalf("max_output_tokens 未映射: %v", got["max_tokens"])
	}
	sys, _ := got["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != "你是助手" {
		t.Fatalf("instructions 未转 system: %v", got["system"])
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("应 1 条消息: %v", msgs)
	}
	msg := msgs[0].(map[string]any)
	if msg["role"] != "user" {
		t.Fatalf("角色应为 user: %v", msg)
	}
}

func TestResponsesConvertItems(t *testing.T) {
	got, err := ConvertResponsesRequest(map[string]any{
		"model": "glm-5.3-flash",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "查天气"},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "get_weather", "arguments": `{"city":"台北"}`},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "晴 28 度"},
			map[string]any{"type": "reasoning", "summary": "略"}, // 忽略
		},
		"tools": []any{map[string]any{
			"type": "function", "name": "get_weather", "description": "查天气",
			"parameters": map[string]any{"type": "object"},
		}},
		"reasoning": map[string]any{"effort": "high"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := got["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("扁平 tools 未转换: %v", got["tools"])
	}
	oc, _ := got["output_config"].(map[string]any)
	if oc["effort"] != "high" {
		t.Fatalf("reasoning.effort 未映射: %v", got["output_config"])
	}
	msgs, _ := got["messages"].([]any)
	// user → assistant(tool_use) → user(tool_result) 共 3 条
	if len(msgs) != 3 {
		t.Fatalf("应 3 条消息: %v", msgs)
	}
	if msgs[1].(map[string]any)["role"] != "assistant" {
		t.Fatalf("function_call 应成 assistant 消息: %v", msgs[1])
	}
	last := msgs[2].(map[string]any)
	if last["role"] != "user" {
		t.Fatalf("function_call_output 应成 user 消息: %v", last)
	}
	block := last["content"].([]any)[0].(map[string]any)
	if block["type"] != "tool_result" || block["tool_use_id"] != "call_1" {
		t.Fatalf("tool_result 绑定不符: %v", block)
	}
}

func TestResponsesPreviousResponseIDRejected(t *testing.T) {
	_, err := ConvertResponsesRequest(map[string]any{
		"model": "glm-5.3-flash", "previous_response_id": "resp_x", "input": "hi",
	})
	if err == nil || !strings.Contains(err.Error(), "previous_response_id") {
		t.Fatalf("previous_response_id 应 400: %v", err)
	}
}

func TestResponsesConvertResponseShape(t *testing.T) {
	got := ConvertResponsesResponse(map[string]any{
		"id": "msg_a", "model": "GLM-5.3", "stop_reason": "tool_use",
		"usage": map[string]any{"input_tokens": 6, "output_tokens": 3},
		"content": []any{
			map[string]any{"type": "text", "text": "部分"},
			map[string]any{"type": "tool_use", "id": "call_1", "name": "f", "input": map[string]any{"a": 1}},
		},
	})
	if got == nil {
		t.Fatal("不应返回 nil")
	}
	if got["object"] != "response" || got["status"] != "completed" {
		t.Fatalf("顶层形态不符: %v", got)
	}
	output, _ := got["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("应 2 个 output item: %v", output)
	}
	msgItem := output[0].(map[string]any)
	if msgItem["type"] != "message" {
		t.Fatalf("首 item 应为 message: %v", msgItem)
	}
	text := msgItem["content"].([]any)[0].(map[string]any)
	if text["type"] != "output_text" || text["text"] != "部分" {
		t.Fatalf("output_text 不符: %v", text)
	}
	call := output[1].(map[string]any)
	if call["type"] != "function_call" || call["call_id"] != "call_1" || call["arguments"] != `{"a":1}` {
		t.Fatalf("function_call item 不符: %v", call)
	}
	usage := got["usage"].(map[string]any)
	if usage["input_tokens"] != float64(6) || usage["total_tokens"] != float64(9) {
		t.Fatalf("usage 不符: %v", usage)
	}
}

// TestFunctionCallOutputAcceptsContentItems function_call_output.output 为
// content items 数组时不得被静默转成空串。
//
// Responses 契约允许该字段是字符串或数组；Codex 在工具结果无 structured
// content 时固定发数组。只做字符串断言会让整段工具输出变成空 text 块，
// 模型随即失去工具上下文。
func TestFunctionCallOutputAcceptsContentItems(t *testing.T) {
	got, err := ConvertResponsesRequest(map[string]any{
		"model": "glm-5.3-flash",
		"input": []any{
			map[string]any{"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": []any{
				map[string]any{"type": "output_text", "text": "第一段"},
				map[string]any{"type": "output_text", "text": "第二段"},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := got["messages"].([]any)
	last := msgs[len(msgs)-1].(map[string]any)
	block := last["content"].([]any)[0].(map[string]any)
	content, _ := block["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("数组 output 应保留两段文本: %v", content)
	}
	for i, want := range []string{"第一段", "第二段"} {
		if content[i].(map[string]any)["text"] != want {
			t.Fatalf("第 %d 段文本不符: %v", i, content[i])
		}
	}
}

// TestResponsesUsageIncludesCacheTokens Responses 的 usage 必须与
// chat/completions 路径一致地计入缓存 token。
//
// Anthropic 的 input_tokens 不含缓存读写；Codex 从
// input_tokens_details.cached_tokens 读取命中量并据此判断上下文压缩阈值，
// 漏算会让用量被严重低估。
func TestResponsesUsageIncludesCacheTokens(t *testing.T) {
	got := responsesUsage(map[string]any{
		"input_tokens":                float64(10),
		"output_tokens":               float64(5),
		"cache_read_input_tokens":     float64(100),
		"cache_creation_input_tokens": float64(20),
	})
	if got["input_tokens"] != float64(130) {
		t.Fatalf("input_tokens 应含缓存读写: %v", got["input_tokens"])
	}
	if got["total_tokens"] != float64(135) {
		t.Fatalf("total_tokens 不符: %v", got["total_tokens"])
	}
	details, _ := got["input_tokens_details"].(map[string]any)
	if details["cached_tokens"] != float64(100) {
		t.Fatalf("应暴露 cached_tokens: %v", details)
	}
}

// TestConvertResponsesResponseRejectsEmptyID id 缺失时不得产出 "resp_" 空 id。
func TestConvertResponsesResponseRejectsEmptyID(t *testing.T) {
	if got := ConvertResponsesResponse(map[string]any{
		"content": []any{map[string]any{"type": "text", "text": "hi"}},
	}); got != nil {
		t.Fatalf("无 id 应拒绝: %v", got)
	}
	if got := ConvertResponsesResponse(map[string]any{"id": "m1"}); got != nil {
		t.Fatalf("无 content 应拒绝: %v", got)
	}
}

func TestResponsesConvertResponseReasoning(t *testing.T) {
	got := ConvertResponsesResponse(map[string]any{
		"id": "msg_r", "model": "GLM-5.4", "stop_reason": "end_turn",
		"usage": map[string]any{"input_tokens": 6, "output_tokens": 9},
		"content": []any{
			map[string]any{"type": "thinking", "thinking": "推理"},
			map[string]any{"type": "text", "text": "答案"},
		},
	})
	if got == nil {
		t.Fatal("不应返回 nil")
	}
	output, _ := got["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("应含 reasoning + message 两个 output item: %v", output)
	}
	reasoning := output[0].(map[string]any)
	if reasoning["type"] != "reasoning" || reasoning["id"] != "rs_msg_r" {
		t.Fatalf("reasoning item 形态不符: %v", reasoning)
	}
	summary := reasoning["summary"].([]any)[0].(map[string]any)
	if summary["type"] != "summary_text" || summary["text"] != "推理" {
		t.Fatalf("reasoning summary 不符: %v", summary)
	}
	msg := output[1].(map[string]any)
	if msg["type"] != "message" {
		t.Fatalf("第二项应为 message: %v", msg)
	}
	text := msg["content"].([]any)[0].(map[string]any)
	if text["type"] != "output_text" || text["text"] != "答案" {
		t.Fatalf("output_text 不符: %v", text)
	}
}

func TestResponsesStreamReasoning(t *testing.T) {
	upstream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"m_r","model":"GLM-5.4","usage":{"input_tokens":4}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"思"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"考"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"答"}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_r","name":"f"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","usage":{"output_tokens":5}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var events []string
	if err := reencodeResponsesSSE(strings.NewReader(upstream), func(ev string) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(events))
	for _, ev := range events {
		names = append(names, strings.TrimPrefix(strings.SplitN(ev, "\n", 2)[0], "event: "))
	}
	want := []string{
		"response.created",
		"response.output_item.added", // reasoning item（index 0）
		"response.reasoning_summary_part.added",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.delta",
		"response.output_item.added", // message item（index 1）
		"response.output_text.delta",
		"response.output_item.added", // function_call item（index 2）
		"response.function_call_arguments.delta",
		"response.reasoning_summary_text.done",
		"response.reasoning_summary_part.done",
		"response.output_item.done", // reasoning
		"response.output_item.done", // message
		"response.output_item.done", // function_call
		"response.completed",
	}
	if len(names) != len(want) {
		t.Fatalf("事件序列不符: %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("第 %d 个事件应为 %s，得到 %s", i, want[i], names[i])
		}
	}

	var added []map[string]any
	var reasoningDelta string
	var completed map[string]any
	for _, ev := range events {
		lines := strings.SplitN(ev, "\n", 2)
		name := strings.TrimPrefix(lines[0], "event: ")
		var obj map[string]any
		if json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &obj) != nil {
			continue
		}
		switch name {
		case "response.output_item.added":
			added = append(added, obj)
		case "response.reasoning_summary_text.delta":
			reasoningDelta += stringOf(obj["delta"])
		case "response.completed":
			completed = obj
		}
	}
	if reasoningDelta != "思考" {
		t.Fatalf("reasoning_summary_text.delta 拼接不符: %q", reasoningDelta)
	}
	if len(added) != 3 {
		t.Fatalf("应宣告 reasoning/message/function_call 三个 item: %v", added)
	}
	if added[0]["output_index"] != float64(0) || added[0]["item"].(map[string]any)["type"] != "reasoning" {
		t.Fatalf("reasoning item 应在 index 0: %v", added[0])
	}
	if added[1]["output_index"] != float64(1) || added[1]["item"].(map[string]any)["type"] != "message" {
		t.Fatalf("message item 应在 index 1: %v", added[1])
	}
	if added[2]["output_index"] != float64(2) || added[2]["item"].(map[string]any)["type"] != "function_call" {
		t.Fatalf("function_call item 应在 index 2: %v", added[2])
	}

	resp := completed["response"].(map[string]any)
	output := resp["output"].([]any)
	if len(output) != 3 {
		t.Fatalf("completed 应含 reasoning + message + function_call: %v", output)
	}
	if output[0].(map[string]any)["type"] != "reasoning" ||
		output[1].(map[string]any)["type"] != "message" ||
		output[2].(map[string]any)["type"] != "function_call" {
		t.Fatalf("completed output 顺序不符: %v", output)
	}
	summary := output[0].(map[string]any)["summary"].([]any)[0].(map[string]any)
	if summary["text"] != "思考" {
		t.Fatalf("completed reasoning summary 不符: %v", summary)
	}
	fc := output[2].(map[string]any)
	if fc["id"] != "fc_call_r" || fc["arguments"] != `{"a":1}` {
		t.Fatalf("function_call 内容不符: %v", fc)
	}
}

func TestResponsesStreamEvents(t *testing.T) {
	upstream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"m1","model":"GLM-5.3","usage":{"input_tokens":4}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"你好"}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"c1","name":"f"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","usage":{"output_tokens":2}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var events []string
	if err := reencodeResponsesSSE(strings.NewReader(upstream), func(ev string) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(events))
	for _, ev := range events {
		name := strings.SplitN(ev, "\n", 2)[0]
		names = append(names, strings.TrimPrefix(name, "event: "))
	}
	// 事件序列契约（依据 Codex CLI 的 responses.rs / turn.rs）：
	//   - 文字增量前必须先有 message 的 output_item.added，否则 Codex 的
	//     active_item 为空，output_text.delta 会被丢弃（debug 下 panic）。
	//   - 每个 item 都要有 output_item.done，Codex 只在该事件里排入工具任务。
	want := []string{
		"response.created",
		"response.output_item.added", // message item（文字前宣告）
		"response.output_text.delta",
		"response.output_item.added", // function_call item
		"response.function_call_arguments.delta",
		"response.output_item.done", // message
		"response.output_item.done", // function_call
		"response.completed",
	}
	if len(names) != len(want) {
		t.Fatalf("事件序列不符: %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("第 %d 个事件应为 %s，得到 %s", i, want[i], names[i])
		}
	}

	// completed 事件携带完整 output 与 usage
	var payload map[string]any
	for _, ev := range events {
		if strings.Contains(ev, "response.completed") {
			dataLine := strings.SplitN(ev, "\n", 2)[1]
			if err := json.Unmarshal([]byte(strings.TrimPrefix(dataLine, "data: ")), &payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	resp, _ := payload["response"].(map[string]any)
	if resp["status"] != "completed" {
		t.Fatalf("completed 状态不符: %v", resp)
	}
	output, _ := resp["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("completed 应含 message + function_call: %v", output)
	}
	usage, _ := resp["usage"].(map[string]any)
	if usage["input_tokens"] != float64(4) || usage["output_tokens"] != float64(2) {
		t.Fatalf("completed usage 不符: %v", usage)
	}

	// output_item.added 与 function_call_arguments.delta 必须用同一个 item_id，
	// 否则客户端无法把参数增量关联到对应工具调用。
	var addedID, deltaID string
	for _, ev := range events {
		data := strings.TrimPrefix(strings.SplitN(ev, "\n", 2)[1], "data: ")
		var obj map[string]any
		if json.Unmarshal([]byte(data), &obj) != nil {
			continue
		}
		switch {
		case strings.Contains(ev, "response.output_item.added"):
			if item, ok := obj["item"].(map[string]any); ok {
				addedID = stringOf(item["id"])
			}
		case strings.Contains(ev, "response.function_call_arguments.delta"):
			deltaID = stringOf(obj["item_id"])
		}
	}
	if addedID == "" || deltaID == "" {
		t.Fatalf("未捕获到 item id: added=%q delta=%q", addedID, deltaID)
	}
	if addedID != deltaID {
		t.Fatalf("item_id 必须一致: added=%q delta=%q", addedID, deltaID)
	}
}

func TestResponsesE2ENonStream(t *testing.T) {
	f := newFixture(t)
	f.respond = func(int) (int, string, string) {
		return http.StatusOK, "application/json",
			`{"id":"msg_a","type":"message","role":"assistant","model":"GLM-5.3",
			  "stop_reason":"end_turn","usage":{"input_tokens":6,"output_tokens":3},
			  "content":[{"type":"text","text":"回答"}]}`
	}
	code, body := post(f, t, "sk-test", `{"model":"glm-5.3-flash","input":"你好"}`)
	if code != http.StatusOK {
		t.Fatalf("应 200: %d %s", code, body)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["object"] != "response" {
		t.Fatalf("应 response 对象: %s", body)
	}
	up := f.lastUpstream()
	if up.Body["max_tokens"] != float64(8192) {
		t.Fatalf("缺省 max_tokens 应 8192: %v", up.Body["max_tokens"])
	}
}

func TestResponsesE2EStream(t *testing.T) {
	f := newFixture(t)
	f.respond = func(int) (int, string, string) {
		return http.StatusOK, "text/event-stream",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"GLM-5.3\",\"usage\":{\"input_tokens\":4}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"回复\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	code, body := post(f, t, "sk-test", `{"model":"glm-5.3-flash","input":"hi","stream":true}`)
	if code != http.StatusOK {
		t.Fatalf("应 200: %d %s", code, body)
	}
	if !strings.Contains(body, "event: response.created") ||
		!strings.Contains(body, "event: response.output_text.delta") ||
		!strings.Contains(body, "event: response.completed") {
		t.Fatalf("response.* 事件缺失: %s", body)
	}
}

// post /v1/responses 请求助手（与 postChat 同源 fixture）。
func post(f *fixture, t *testing.T, key, payload string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/v1/responses", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(raw)
}

func TestResponsesMergesConsecutiveFunctionCalls(t *testing.T) {
	got, err := ConvertResponsesRequest(map[string]any{
		"model": "glm-5.3-flash",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "查兩個城市"},
			map[string]any{"type": "message", "role": "assistant", "content": "我來查詢"},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "weather", "arguments": `{"city":"台北"}`},
			map[string]any{"type": "function_call", "call_id": "call_2", "name": "weather", "arguments": `{"city":"高雄"}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := got["messages"].([]any)
	// user → 單一 assistant（含 1 text + 2 tool_use）
	if len(msgs) != 2 {
		t.Fatalf("連續 assistant 與 function_call 應合併為 1 條 assistant 訊息，實際訊息數: %d (%v)", len(msgs), msgs)
	}
	asst := msgs[1].(map[string]any)
	if asst["role"] != "assistant" {
		t.Fatalf("角色應為 assistant: %v", asst)
	}
	blocks := asst["content"].([]any)
	if len(blocks) != 3 {
		t.Fatalf("assistant content 應含 1 text + 2 tool_use，實際: %v", blocks)
	}
	if blocks[0].(map[string]any)["type"] != "text" ||
		blocks[1].(map[string]any)["type"] != "tool_use" ||
		blocks[2].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("合併後的 block 類型順序不符: %v", blocks)
	}
}

func TestResponsesDispatchHandlesError(t *testing.T) {
	feed := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"m_err","model":"GLM-5.3","usage":{}}}`,
		``,
		`event: error`,
		`data: {"type":"error","error":{"type":"overloaded_error","message":"upstream overloaded"}}`,
		``,
	}, "\n")

	var events []string
	err := reencodeResponsesSSE(strings.NewReader(feed), func(ev string) error {
		events = append(events, ev)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "upstream overloaded") {
		t.Fatalf("error 事件應返回非 nil 錯誤並含上游訊息，實際: %v", err)
	}
	hasFailed := false
	for _, ev := range events {
		if strings.HasPrefix(ev, "event: response.failed\n") {
			hasFailed = true
		}
	}
	if !hasFailed {
		t.Fatalf("上游 error 事件應發出 response.failed，實際事件: %v", events)
	}
}

func TestResponsesInputJsonDeltaRoutedByIndex(t *testing.T) {
	// 兩個平行 tool_use（上游 block index 分別為 1 與 3），交錯送出 input_json_delta
	feed := strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"m_par","model":"GLM-5.3","usage":{}}}`,
		``,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_A","name":"fnA"}}`,
		``,
		`data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_B","name":"fnB"}}`,
		``,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
		``,
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"b\":"}}`,
		``,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
		``,
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"2}"}}`,
		``,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var completed map[string]any
	err := reencodeResponsesSSE(strings.NewReader(feed), func(ev string) error {
		if strings.HasPrefix(ev, "event: response.completed\n") {
			data := strings.TrimPrefix(strings.SplitN(ev, "\n", 2)[1], "data: ")
			return json.Unmarshal([]byte(data), &completed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := completed["response"].(map[string]any)
	output := resp["output"].([]any)
	if len(output) != 3 {
		t.Fatalf("應含 message + 2 個 function_call，實際: %v", output)
	}
	fcA := output[1].(map[string]any)
	fcB := output[2].(map[string]any)
	if fcA["arguments"] != `{"a":1}` || fcB["arguments"] != `{"b":2}` {
		t.Fatalf("交錯 input_json_delta 應依 block index 路由至正確工具，實際 A=%v B=%v", fcA["arguments"], fcB["arguments"])
	}
}

func TestResponsesEffortNormalization(t *testing.T) {
	got, err := ConvertResponsesRequest(map[string]any{
		"model": "GLM-5.4", "input": "hi",
		"reasoning": map[string]any{"effort": "medium"},
	})
	if err != nil {
		t.Fatal(err)
	}
	oc, ok := got["output_config"].(map[string]any)
	if !ok || oc["effort"] != "high" {
		t.Fatalf("medium 應映射為 high: %v", got["output_config"])
	}

	got, err = ConvertResponsesRequest(map[string]any{
		"model": "glm-5.3-flash", "input": "hi",
		"reasoning": map[string]any{"effort": "none"},
	})
	if err != nil {
		t.Fatal(err)
	}
	oc, ok = got["output_config"].(map[string]any)
	if !ok || oc["effort"] != "low" {
		t.Fatalf("Flash 關閉思考應映射為 low: %v", got["output_config"])
	}
}
