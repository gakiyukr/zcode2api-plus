package gateway

import (
	"strings"
	"testing"
	"time"
)

func TestStreamMetricsAfterTTFT(t *testing.T) {
	now := time.Now()
	m := NewStreamMetrics(now)
	m.Observe(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]any{"input_tokens": float64(100)}}}, now)
	m.Observe(map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "a"}}, now.Add(1000*time.Millisecond))
	m.Observe(map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "thinking_delta", "thinking": "h"}}, now.Add(1500*time.Millisecond))
	m.Observe(map[string]any{"type": "message_delta", "usage": map[string]any{"output_tokens": float64(101)}}, now.Add(1500*time.Millisecond))
	// 100 tokens / 0.5s = 200 tok/s（排除首 token 與 TTFT）
	if got := m.TokensPerSecond(); got < 199 || got > 201 {
		t.Fatalf("after-TTFT 速度應約 200 tok/s: %v", got)
	}
}

func TestSSEMetricsSinkPassthrough(t *testing.T) {
	sink := &sseMetricsSink{m: NewStreamMetrics(time.Now())}
	feed := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"a\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"b\"},\"usage\":{\"output_tokens\":3}}\n\n"
	if _, err := sink.Write([]byte(feed)); err != nil {
		t.Fatal(err)
	}
	sink.Finish()
	if sink.m.tokens != 3 {
		t.Fatalf("應解析出 3 tokens: %d", sink.m.tokens)
	}
	if snap := StreamSpeedSnapshot(); snap["samples"].(int64) < 1 {
		t.Fatalf("應紀錄速度樣本: %v", snap)
	}
	_ = strings.TrimSpace(feed)
}
