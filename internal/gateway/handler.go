// HTTP 层：/v1/messages 与 /v1/models。同时导出供 OpenAI 兼容层复用的
// JSON 写出、鉴权错误、请求头汇合工具（M4）。
// 对应 Python 版 routes/gateway.py 的路由与流式透传部分。
package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zcode2api/internal/auth"
	"zcode2api/internal/util"
	"zcode2api/internal/web"
)

// Handler 网关 HTTP 层。
type Handler struct {
	Engine *Engine
	Auth   *auth.Service
}

// Register 在 mux 上注册网关路由（鉴权内建于每个端点）。
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/messages", h.handleMessages)
	mux.HandleFunc("GET /v1/models", h.handleModels)
}

func (h *Handler) handleMessages(w http.ResponseWriter, r *http.Request) {
	if e := h.Auth.VerifyGatewayKey(r); e != nil {
		WriteAuthError(w, e)
		return
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if errors.As(err, new(*http.MaxBytesError)) {
			WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"error": map[string]any{"message": "請求體過大", "type": "request_too_large"},
			})
			return
		}
		WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": "請求體不是合法 JSON", "type": "invalid_request_error"},
		})
		return
	}
	if body == nil {
		WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{"message": "請求體不能為空", "type": "invalid_request_error"},
		})
		return
	}

	// 入口整形一次（不含 system 注入；每账号副本内注入，见 engine.tryAccount）
	NormalizeBody(body, false)

	result := h.Engine.RunMessages(r.Context(), body, IncomingHeaders(r), func(d Delivery) error {
		return passthroughDeliver(w, d)
	})
	if result.Delivered {
		return
	}
	WriteJSONWithRetry(w, result.Status, result.Body, result.RetryAfter)
}

func (h *Handler) handleModels(w http.ResponseWriter, r *http.Request) {
	if e := h.Auth.VerifyGatewayKey(r); e != nil {
		WriteAuthError(w, e)
		return
	}
	// 模型清单来自全部账号额度快照（上游 billing/balance 的真实模型）；
	// 无账号或快照为空时回退静态清单（CollectModels）。
	ids := h.Engine.CollectModels()
	// 双兼容超集（M4）：每项同时带 Anthropic 侧 id/display_name/type 与
	// OpenAI 侧 object/created/owned_by，顶层 object:list
	data := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]any{
			"id":           id,
			"type":         "model",
			"display_name": id,
			"created_at":   "2025-01-01T00:00:00Z",
			"object":       "model",
			"created":      float64(1735689600), // 2025-01-01T00:00:00Z
			"owned_by":     "zcode2api",
		})
	}
	WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// passthroughDeliver 字节级透传上游响应；SSE 每 chunk flush。
func passthroughDeliver(w http.ResponseWriter, d Delivery) error {
	w.Header().Set("Content-Type", d.ContentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(d.StatusCode)

	flusher, _ := w.(http.Flusher)
	sink := &sseMetricsSink{m: NewStreamMetrics(time.Now())}
	reader := io.TeeReader(d.Body, sink)
	buf := make([]byte, 32*1024)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			sink.Finish()
			if tps := sink.m.TokensPerSecond(); tps > 0 {
				web.Ok("speed", fmt.Sprintf("%.1f tok/s（%d tokens，%.0f ms）", tps, sink.m.tokens, sink.m.GenerationMs()))
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// IncomingHeaders 汇合客户端请求头（多值逗号连接，对齐 Python request.headers）。
func IncomingHeaders(r *http.Request) map[string]string {
	out := map[string]string{}
	for k, vs := range r.Header {
		out[k] = strings.Join(vs, ", ")
	}
	return out
}

// WriteJSONWithRetry 在 WriteJSON 前附加 Retry-After（秒）；retryAfter<=0 時不寫。
func WriteJSONWithRetry(w http.ResponseWriter, status int, body any, retryAfter int) {
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	WriteJSON(w, status, body)
}

func WriteJSON(w http.ResponseWriter, status int, body any) {
	// 与 Python JSONResponse 对齐：紧凑序列化、不转义 HTML、无尾部换行
	data, err := util.MarshalJSON(body)
	if err != nil {
		http.Error(w, `{"error":{"message":"响应序列化失败","type":"internal_error"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// WriteAuthError 鉴权错误返回 FastAPI 的 {"detail": ...} 形态（与 Python 版一致）。
func WriteAuthError(w http.ResponseWriter, e *auth.AuthError) {
	WriteJSON(w, e.Status, map[string]any{"detail": e.Message})
}

// AnyToString 对应 Python str(v or "")：nil → 空串。
func AnyToString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
