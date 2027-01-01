package gateway

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"
)

// StreamMetrics 以「首個輸出 token 到最後一個輸出 token」為窗口，
// 搭配上游權威 usage.output_tokens / completion_tokens 計算 after-TTFT 速度
// （對齊 TriDefender/zcode-api 的 StreamMetrics；SSE chunk 不等於 token）。
type StreamMetrics struct {
	tokens        int
	firstOutputAt time.Time
	lastOutputAt  time.Time
	start         time.Time
}

// NewStreamMetrics 建立單次請求的串流速度計量器。
func NewStreamMetrics(now time.Time) *StreamMetrics {
	return &StreamMetrics{start: now}
}

// Observe 餵入一幀已解析的 SSE JSON，更新 token 數與輸出時間窗口。
func (m *StreamMetrics) Observe(payload map[string]any, now time.Time) {
	if m == nil || len(payload) == 0 {
		return
	}
	if u, ok := payload["usage"].(map[string]any); ok {
		for _, key := range []string{"output_tokens", "completion_tokens"} {
			if n, ok := asInt(u[key]); ok && n >= 0 {
				m.tokens = n
				break
			}
		}
	}
	if hasOutputDelta(payload) {
		if m.firstOutputAt.IsZero() {
			m.firstOutputAt = now
		}
		m.lastOutputAt = now
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

func nonempty(s any) bool {
	v, ok := s.(string)
	return ok && v != ""
}

// hasOutputDelta 同時辨識 Anthropic 與 OpenAI 串流增量（含 reasoning / tool）。
func hasOutputDelta(payload map[string]any) bool {
	if payload["type"] == "content_block_delta" {
		if d, ok := payload["delta"].(map[string]any); ok {
			if d["type"] == "text_delta" && nonempty(d["text"]) {
				return true
			}
			if d["type"] == "thinking_delta" && nonempty(d["thinking"]) {
				return true
			}
			if d["type"] == "input_json_delta" && nonempty(d["partial_json"]) {
				return true
			}
		}
	}
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if d, ok := choice["delta"].(map[string]any); ok {
				if nonempty(d["content"]) || nonempty(d["reasoning_content"]) || nonempty(d["reasoning"]) {
					return true
				}
				if fn, ok := d["function_call"].(map[string]any); ok && nonempty(fn["arguments"]) {
					return true
				}
				if tools, ok := d["tool_calls"].([]any); ok {
					for _, raw := range tools {
						if t, ok := raw.(map[string]any); ok {
							if fn, ok := t["function"].(map[string]any); ok && nonempty(fn["arguments"]) {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

// GenerationMs 回傳首末輸出 token 的間隔（毫秒）；不足兩次輸出時為 0。
func (m *StreamMetrics) GenerationMs() float64 {
	if m == nil || m.firstOutputAt.IsZero() || m.lastOutputAt.IsZero() {
		return 0
	}
	return m.lastOutputAt.Sub(m.firstOutputAt).Seconds() * 1000
}

// TokensPerSecond 回傳 after-TTFT 生成速度（token/s）；不足 2 token 或無窗口時為 0。
func (m *StreamMetrics) TokensPerSecond() float64 {
	if m == nil || m.tokens <= 1 {
		return 0
	}
	if ms := m.GenerationMs(); ms > 0 {
		return float64(m.tokens-1) * 1000 / ms
	}
	return 0
}

var (
	streamSpeedMu    sync.Mutex
	streamSpeedCount int64
	streamSpeedSum   float64
	streamSpeedLast  float64
	streamSpeedMax   float64
)

// RecordStreamSpeed 記錄一次有效串流速度（<=0 忽略）。
func RecordStreamSpeed(tps float64) {
	if tps <= 0 || math.IsNaN(tps) || math.IsInf(tps, 0) {
		return
	}
	streamSpeedMu.Lock()
	defer streamSpeedMu.Unlock()
	streamSpeedCount++
	streamSpeedSum += tps
	streamSpeedLast = tps
	if tps > streamSpeedMax {
		streamSpeedMax = tps
	}
}

// StreamSpeedSnapshot 回傳進程啟動以來的串流速度摘要（供 /admin/api/monitor）。
func StreamSpeedSnapshot() map[string]any {
	streamSpeedMu.Lock()
	defer streamSpeedMu.Unlock()
	avg := 0.0
	if streamSpeedCount > 0 {
		avg = streamSpeedSum / float64(streamSpeedCount)
	}
	return map[string]any{
		"samples":  streamSpeedCount,
		"avg_tps":  math.Round(avg*10) / 10,
		"max_tps":  math.Round(streamSpeedMax*10) / 10,
		"last_tps": math.Round(streamSpeedLast*10) / 10,
	}
}

// sseMetricsSink 作為 io.TeeReader 的寫入端，從透傳位元組流中還原 SSE 幀
// 並餵給 StreamMetrics，不修改任何送往客戶端的位元組。
type sseMetricsSink struct {
	m    *StreamMetrics
	buf  strings.Builder
	line strings.Builder
}

func (s *sseMetricsSink) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			s.handleLine(strings.TrimSuffix(s.line.String(), "\r"))
			s.line.Reset()
			continue
		}
		s.line.WriteByte(b)
	}
	return len(p), nil
}

func (s *sseMetricsSink) handleLine(line string) {
	if line == "" {
		if s.buf.Len() > 0 {
			var payload map[string]any
			if err := json.Unmarshal([]byte(s.buf.String()), &payload); err == nil {
				s.m.Observe(payload, time.Now())
			}
			s.buf.Reset()
		}
		return
	}
	if strings.HasPrefix(line, "data:") {
		if s.buf.Len() > 0 {
			s.buf.WriteByte('\n')
		}
		s.buf.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
	}
}

// Finish 處理流尾未以空行收尾的最後一幀並紀錄速度。
func (s *sseMetricsSink) Finish() {
	s.handleLine("")
	if tps := s.m.TokensPerSecond(); tps > 0 {
		RecordStreamSpeed(tps)
	}
}
