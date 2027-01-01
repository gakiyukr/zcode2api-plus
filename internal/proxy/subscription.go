package proxy

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// FetchSubscription 拉取 Clash YAML 或純文字代理訂閱並解析為可用代理 URL 列表。
func FetchSubscription(ctx context.Context, subURL string) ([]string, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("訂閱回應 HTTP %d", resp.StatusCode)
	}
	return ParseSubscription(resp.Body)
}

// ParseSubscription 解析 Clash 訂閱（proxies: 下的簡化 YAML 項目）或每行一條代理 URI。
func ParseSubscription(r interface{ Read([]byte) (int, error) }) ([]string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)

	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			return
		}
		if _, err := NormalizeProxyURL(raw); err != nil {
			return
		}
		seen[raw] = true
		out = append(out, raw)
	}

	var cur map[string]string
	inProxies := false
	flush := func() {
		if cur == nil {
			return
		}
		if u := clashProxyURL(cur); u != "" {
			add(u)
		}
		cur = nil
	}
	for scanner.Scan() {
		raw := scanner.Text()
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "proxies:") {
			flush()
			inProxies = true
			continue
		}
		if inProxies {
			if raw[0] != ' ' && raw[0] != '\t' && !strings.HasPrefix(line, "-") {
				flush()
				inProxies = false
			} else {
				if strings.HasPrefix(line, "-") {
					flush()
					cur = map[string]string{}
					line = strings.TrimSpace(strings.TrimPrefix(line, "-"))
				}
				if cur != nil {
					if k, v, ok := strings.Cut(line, ":"); ok {
						cur[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
					}
				}
				continue
			}
		}
		if strings.Contains(line, "://") {
			add(line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	flush()
	return SortedByHealth(out), nil
}

func clashProxyURL(m map[string]string) string {
	typ := strings.ToLower(m["type"])
	server := strings.TrimSpace(m["server"])
	port := strings.TrimSpace(m["port"])
	if server == "" || port == "" {
		return ""
	}
	if _, err := strconv.Atoi(port); err != nil {
		return ""
	}
	user, pass := m["username"], m["password"]
	var userInfo string
	if user != "" {
		userInfo = url.UserPassword(user, pass).String() + "@"
	}
	switch typ {
	case "http", "https", "socks5", "socks5h":
		return fmt.Sprintf("%s://%s%s:%s", typ, userInfo, server, port)
	default:
		return ""
	}
}
