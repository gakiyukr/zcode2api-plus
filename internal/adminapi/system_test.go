package adminapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"

	"zcode2api/internal/config"
)

func TestSystemInfo(t *testing.T) {
	mux, st, _ := setup(t)

	req := httptest.NewRequest(http.MethodGet, "http://zcode2api.example.com/admin/api/system", nil)
	req.Header.Set("Authorization", "Bearer "+st.AdminKey())
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("系統資訊應 200: %d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("系統資訊 JSON 解析失敗: %v", err)
	}
	if body["version"] != config.AppVersion {
		t.Fatalf("version = %v, want %s", body["version"], config.AppVersion)
	}
	if body["go_version"] != runtime.Version() || body["os"] != runtime.GOOS || body["arch"] != runtime.GOARCH {
		t.Fatalf("執行環境欄位不符: %v", body)
	}
	if body["base_url"] != "https://zcode2api.example.com" {
		t.Fatalf("base_url = %v", body["base_url"])
	}
	if body["db_path"] != config.DBPath || body["data_dir"] != config.DataDir {
		t.Fatalf("路徑欄位不符: db=%v data=%v", body["db_path"], body["data_dir"])
	}
	if int(num(t, body["pid"])) != os.Getpid() {
		t.Fatalf("pid = %v, want %d", body["pid"], os.Getpid())
	}
	if num(t, body["num_cpu"]) < 1 || num(t, body["goroutines"]) < 1 || num(t, body["uptime_seconds"]) < 0 || num(t, body["db_size"]) < 0 {
		t.Fatalf("數值欄位異常: %v", body)
	}
	for _, key := range []string{"started_at", "executable", "commit"} {
		if _, ok := body[key].(string); !ok {
			t.Fatalf("%s 應為字串: %#v", key, body[key])
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/api/system", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未授權應 401: %d", rec.Code)
	}
}
