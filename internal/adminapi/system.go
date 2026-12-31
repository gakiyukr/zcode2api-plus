package adminapi

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"zcode2api/internal/config"
)

// handleSystem 回傳目前執行期資訊，供後台系統頁顯示版本與環境。
func (h *Handler) handleSystem(w http.ResponseWriter, r *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	executable, _ := os.Executable()
	var dbSize int64
	if fi, err := os.Stat(config.DBPath); err == nil {
		dbSize = fi.Size()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        config.AppVersion,
		"commit":         buildCommit(),
		"go_version":     runtime.Version(),
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"data_dir":       absPath(config.DataDir),
		"db_path":        absPath(config.DBPath),
		"db_size":        dbSize,
		"base_url":       requestBaseURL(r),
		"executable":     executable,
		"started_at":     h.StartedAt.UTC().Format(time.RFC3339),
		"uptime_seconds": int64(time.Since(h.StartedAt).Seconds()),
		"pid":            os.Getpid(),
		"num_cpu":        runtime.NumCPU(),
		"goroutines":     runtime.NumGoroutine(),
		"memory_alloc":   mem.Alloc,
	})
}

// absPath 將相對路徑轉成絕對路徑，方便系統頁直接顯示實際位置。
func absPath(path string) string {
	if path == "" {
		return ""
	}
	if p, err := filepath.Abs(path); err == nil {
		return p
	}
	return path
}

// buildCommit 從 Go 建置資訊讀取 VCS revision（短雜湊）；無資訊時回空字串。
func buildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key != "vcs.revision" {
			continue
		}
		rev := strings.TrimSpace(setting.Value)
		if len(rev) > 7 {
			rev = rev[:7]
		}
		return rev
	}
	return ""
}

// requestBaseURL 由反向代理標頭與 Host 推導目前管理介面來源。
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return ""
	}
	return (&url.URL{Scheme: scheme, Host: host}).String()
}
