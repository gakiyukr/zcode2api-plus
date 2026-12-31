package util

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// JWTUserID 解析 JWT payload 的 user_id（官方客戶端以 user_id 標識用戶），
// 沒有 user_id 時以 sub 兜底；不驗證簽名，只用於顯示與事件上報的識別。
func JWTUserID(jwtToken string) string {
	parts := splitJWTPayload(jwtToken)
	if parts == "" {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal([]byte(parts), &claims); err != nil {
		return ""
	}
	for _, key := range []string{"user_id", "sub"} {
		if s, ok := claims[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// splitJWTPayload 解 base64url payload（第一、二個點之間）；無效返回空串。
func splitJWTPayload(token string) string {
	first := strings.Index(token, ".")
	if first < 0 {
		return ""
	}
	second := strings.Index(token[first+1:], ".")
	if second < 0 {
		return ""
	}
	seg := token[first+1 : first+1+second]
	if seg == "" {
		return ""
	}
	if padded, err := base64.URLEncoding.DecodeString(seg); err == nil {
		return string(padded)
	}
	if raw, err := base64.RawURLEncoding.DecodeString(seg); err == nil {
		return string(raw)
	}
	return ""
}
