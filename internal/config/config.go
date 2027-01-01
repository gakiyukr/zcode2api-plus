// Package config 承载全部运行期配置：环境变量 + 默认值。
// 对应 Python 版 app/settings.py；账号与凭证不在此处，
// 而是持久化到数据目录（见 internal/store）。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"zcode2api/internal/util"
)

// osRelease 缓存 OsRelease() 的平台探测结果（探测只做一次）。
var osRelease string

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return def
	}
	// 与 Python 版一致：非空且不在假值集合内的一律按真处理。
	switch v {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// parseSemver 解析嚴格的 x.y.z 版本號（三段非負整數）。
func parseSemver(v string) (int, int, int, bool) {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" {
			return 0, 0, 0, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

// semverNewer 回報 a 是否嚴格新於 b；任一方非 x.y.z 時回傳 false。
func semverNewer(a, b string) bool {
	amaj, amin, apat, aok := parseSemver(a)
	bmaj, bmin, bpat, bok := parseSemver(b)
	if !aok || !bok {
		return false
	}
	if amaj != bmaj {
		return amaj > bmaj
	}
	if amin != bmin {
		return amin > bmin
	}
	return apat > bpat
}

// highestEngineVersion 掃描 ZCode runtime/provider/<平台>/<版本> 目錄，
// 回傳最高的 x.y.z 版本號；找不到時回傳空串。
func highestEngineVersion(root string) string {
	platforms, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	best := ""
	for _, platform := range platforms {
		if !platform.IsDir() {
			continue
		}
		versions, err := os.ReadDir(filepath.Join(root, platform.Name()))
		if err != nil {
			continue
		}
		for _, version := range versions {
			if !version.IsDir() {
				continue
			}
			name := version.Name()
			if _, _, _, ok := parseSemver(name); !ok {
				continue
			}
			if best == "" || semverNewer(name, best) {
				best = name
			}
		}
	}
	return best
}

// installedZCodeVersion 讀取本機 ZCode 客戶端已解包的最高 engine 版本。
// 目錄規則同 magpie：<dataBaseDir 或家目錄>/.zcode/v2/runtime/provider/<平台>/<版本>。
func installedZCodeVersion() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	base := home
	settingPath := filepath.Join(home, ".zcode", "v2", "setting.json")
	if data, err := os.ReadFile(settingPath); err == nil {
		var setting struct {
			DataBaseDir string `json:"dataBaseDir"`
		}
		if json.Unmarshal(data, &setting) == nil {
			if dir := strings.TrimSpace(setting.DataBaseDir); dir != "" && filepath.IsAbs(dir) {
				base = dir
			}
		}
	}
	return highestEngineVersion(filepath.Join(base, ".zcode", "v2", "runtime", "provider"))
}

// resolveClientVersion 決定向上游宣告的客戶端版本：
// 環境變數（ZCODE_CLIENT_VERSION → ZCODE_APP_VERSION）> 本機已安裝且較新的
// ZCode 客戶端 > DefaultClientVersion。
func resolveClientVersion() string {
	if v := strings.TrimSpace(os.Getenv("ZCODE_CLIENT_VERSION")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("ZCODE_APP_VERSION")); v != "" {
		return v
	}
	if installed := installedZCodeVersion(); installed != "" && semverNewer(installed, DefaultClientVersion) {
		return installed
	}
	return DefaultClientVersion
}

// ── 目录 ────────────────────────────────────────────────────────────────────
// 数据目录：相对路径按进程工作目录解析并转为绝对路径。
// （与 Python 版的差异：Python 相对仓库根解析；Go 二进制无固定根。）
var DataDir = resolveDir("ZCODE_DATA_DIR", "data")

// DBPath 账号与设置数据库；测试可直接覆写。
var DBPath = filepath.Join(DataDir, "accounts.db")

func resolveDir(key, def string) string {
	raw := env(key, def)
	if filepath.IsAbs(raw) {
		return raw
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return raw
	}
	return abs
}

// ── 服务 ────────────────────────────────────────────────────────────────────
var (
	Port = envInt("ZCODE_PORT", 3000)
	Host = env("ZCODE_HOST", "0.0.0.0")
)

// ── 鉴权 ────────────────────────────────────────────────────────────────────
// 密钥初始值：仅在 meta 表缺失（或后台密码仍为历史默认值）时生效，写入后以数据库为准。
// 未设置环境变量时由 store 首次启动随机生成（见 internal/store 的引导逻辑）。
var (
	AdminKeyEnv   = env("ZCODE_ADMIN_KEY", "")
	GatewayKeyEnv = env("ZCODE_GATEWAY_KEY", "")
)

// ── 验证码 ──────────────────────────────────────────────────────────────────
var (
	CaptchaConfigCacheTTL = int64(envInt("CAPTCHA_CONFIG_CACHE_TTL", 600_000)) // ms，上游配置
	CaptchaManualCacheTTL = int64(envInt("CAPTCHA_MANUAL_CACHE_TTL", 45_000))  // ms，人工回填

	// 每次求解超时（秒）。与同组 CaptchaBrowser* 一致做下界钳制：0 或负值会让
	// deadline 立即过期（每次求解都瞬时超时且不触发冷却），极大值会在
	// time.Duration 乘法处溢出成负值，同样立即超时。
	CaptchaSolveTimeout = min(max(1, envInt("ZCODE_CAPTCHA_TIMEOUT", 40)), 3600)

	// 真实 Chromium（rod 驱动 cloakbrowser 下载的浏览器二进制）。
	CaptchaBrowserEnabled         = envBool("ZCODE_CAPTCHA_BROWSER", false)
	CaptchaBrowserWorkers         = max(1, envInt("ZCODE_CAPTCHA_BROWSER_WORKERS", 1))
	CaptchaBrowserStartupTimeout  = max(5, envInt("ZCODE_CAPTCHA_BROWSER_STARTUP_TIMEOUT", 90))
	CaptchaBrowserRequestTimeout  = max(5, envInt("ZCODE_CAPTCHA_BROWSER_REQUEST_TIMEOUT", 45))
	CaptchaBrowserQueueTimeout    = max(1, envInt("ZCODE_CAPTCHA_BROWSER_QUEUE_TIMEOUT", 60))
	CaptchaBrowserShutdownTimeout = max(1, envInt("ZCODE_CAPTCHA_BROWSER_SHUTDOWN_TIMEOUT", 10))
	CaptchaBrowserFailureCooldown = max(1, envInt("ZCODE_CAPTCHA_BROWSER_FAILURE_COOLDOWN", 60))
	// 显式指定浏览器可执行文件；缺省时按 cloakbrowser 缓存目录自动发现
	//（CLOAKBROWSER_BINARY_PATH / CLOAKBROWSER_CACHE_DIR，见 internal/captcha/solve.go）。
	CaptchaBrowserBin = env("ZCODE_CAPTCHA_BROWSER_BIN", "")
)

// ── Async 空闲池 ────────────────────────────────────────────────────────────
var (
	AsyncEnabled       = envBool("ZCODE_ASYNC_ENABLED", true)
	AsyncTicketTimeout = max(30, envInt("ZCODE_ASYNC_TICKET_TIMEOUT", 300))
	AsyncMaxRetries    = max(0, envInt("ZCODE_ASYNC_MAX_RETRIES", 3))
)

// ── 用量监控 ────────────────────────────────────────────────────────────────
var (
	QuotaRefreshInterval = envInt("ZCODE_QUOTA_REFRESH_INTERVAL", 60) // 秒，0=关闭
	CoolingSeconds       = envInt("ZCODE_COOLING_SECONDS", 300)       // 限流冷却（秒）
)

// ── 上游端点 ────────────────────────────────────────────────────────────────
var (
	UpstreamZai         = env("ZAI_UPSTREAM_URL", "https://zcode.z.ai/api/v1/zcode-plan/anthropic/v1/messages")
	UpstreamZaiFallback = env("ZAI_FALLBACK_URL", "https://api.z.ai/api/anthropic/v1/messages")

	// ZCode 计费 / 额度查询端点（不可配置，与官方客户端一致）。
	ZcodeBillingBase = "https://zcode.z.ai/api/v1/zcode-plan"

	// DefaultClientVersion 環境未指定且本機沒有較新 ZCode 客戶端時使用的版本。
	// zcode.z.ai 已停止服務 4.0.0（回 200 空信封），需跟隨最新 ZCode 4.2.x。
	DefaultClientVersion = "4.2.1"

	// ZcodeClientVersion 是向上游宣告的 ZCode 客戶端版本：
	// ZCODE_CLIENT_VERSION（或 magpie 慣例的 ZCODE_APP_VERSION）優先；
	// 否則讀本機 ZCode 客戶端已解包的 engine 版本（取最高）；
	// 都沒有時用 DefaultClientVersion。上游按此版本判定是否服務，
	// 舊版本會被靜默拒絕（HTTP 200 空信封）。
	ZcodeClientVersion = resolveClientVersion()
	// ZcodeBillingVersion 計費／額度／領取鏈使用的客戶端版本號，預設與
	// ZcodeClientVersion 一致，必要時可獨立覆蓋。
	ZcodeBillingVersion = env("ZCODE_BILLING_VERSION", ZcodeClientVersion)
	// ai-sdk/anthropic 是官方 CLI 請求 UA 的固定後綴（ZCode/4.2.1 ai-sdk/anthropic/3.0.81）。
	ZcodeSDKVersion = env("ZCODE_SDK_VERSION", "3.0.81")
	// ZcodeClientPlatform 对齐官方 X-Platform（Node 的 process.platform-arch）。
	ZcodeClientPlatform = env("ZCODE_CLIENT_PLATFORM", ClientPlatform())

	UserAgent = env("UPSTREAM_USER_AGENT", "ZCode/"+ZcodeClientVersion+" ai-sdk/anthropic/"+ZcodeSDKVersion)

	// UpstreamHTTP2 控制上游 Transport 是否嘗試 HTTP/2；預設 true 保持既有行為，
	// 設 false 用於 A/B 驗證上游或代理對 HTTP/2 SSE 流控的差異。
	UpstreamHTTP2 = envBool("ZCODE_UPSTREAM_HTTP2", true)
	// FingerprintHost 實驗開關：true 時使用宿主平台 SKU（對齊 magpie 無 computer
	// 時的行為），預設 false 維持桌面 SKU 偽裝。
	FingerprintHost = envBool("ZCODE_FINGERPRINT_HOST", false)
	// DefaultEffort 是 GLM-5.3/5.4 未指定思考強度時的預設檔位（對齊 ZCode 型錄 defaultLevel=max）。
	// 設為 off/none/disabled 可在不帶 effort 的請求上停用預設思考模板。
	DefaultEffort = strings.TrimSpace(os.Getenv("ZCODE_DEFAULT_EFFORT"))
	// ThinkingClear 控制 GLM-5.4 thinking.clear_thinking（true/false 強制覆蓋；空則跟隨客戶端）。
	ThinkingClear = strings.TrimSpace(os.Getenv("ZCODE_THINKING_CLEAR"))
	// ClaimWeekendOnly 為 true 時僅在北京時間週末窗口（週六 00:00 → 週一 00:00）
	// 探測／領取活動套餐，避免非窗口期消耗 impression-dedup 的投放資格。
	ClaimWeekendOnly = env("ZCODE_CLAIM_WEEKEND_ONLY", "")
	// CaptchaCPULimitPercent 是驗證碼解題的宿主 CPU 上限（0/100=不限速）。
	CaptchaCPULimitPercent = envFloat("ZCODE_CAPTCHA_CPU_LIMIT_PCT", 100)
	// SessionDirect 實驗開關：true 時客戶端已是 UUID 的 session 直接沿用
	// （對齊 magpie sessionOf），預設 false 維持跨帳號隔離的 UUID v5 派生。
	SessionDirect = envBool("ZCODE_SESSION_DIRECT", false)
	// DeviceMidOverride 全域覆蓋帳號 device_mid（A/B 對齊 magpie 時用）；留空時
	// 使用帳號派生值或 store 的 device_mid:<id> 設定。
	DeviceMidOverride = env("ZCODE_DEVICE_MID_OVERRIDE", "")

	// ClientLanguage / ClientTimezone 官方客户端取本机 locale 与时区；
	// 服务器进程没有用户 locale，默认 unknown（magpie 同款回退值，已验证可通过）。
	ClientLanguage = env("ZCODE_CLIENT_LANGUAGE", "unknown")
	ClientTimezone = env("ZCODE_CLIENT_TIMEZONE", "unknown")
	// OsVersionOverride 覆盖 X-Os-Version（X-Os-Release）；留空时按平台自动探测。
	OsVersionOverride = env("ZCODE_OS_VERSION", "")

	// EdgeHoldSeconds 本机出口被上游边缘防火墙（405 拦截页）封锁后的全局熔断时长。
	// 熔断期内所有账号停止请求 zcode.z.ai——继续请求只会让计数中的防火墙更确定。
	EdgeHoldSeconds = envInt("ZCODE_EDGE_HOLD_SECONDS", 180)
	// RestrictedCooldownSeconds 上游风控 3012 拒绝后的账号冷却时长（账号级限制，
	// 官方 App 同样被拒；magpie 观察为持续性限制，30 分钟后重试探测）。
	RestrictedCooldownSeconds = envInt("ZCODE_RESTRICTED_COOLDOWN", 1800)
	// SuspensionHoldSeconds 上游明确宣告 Start Plan 账号因违规使用（例如代理到
	// 非 ZCode 客户端）被停用时的账号冷却时长。上游不给解封时间，观察到的停用
	// 超过 9 小时，期间继续请求只会加重风控计数（magpie 0.1.85 设 24 小时）。
	SuspensionHoldSeconds = max(60, envInt("ZCODE_SUSPENSION_HOLD_SECONDS", 86400))

	// Start Plan 併發閘門與自適應收窄（對齊 magpie zcode 0.1.56~0.1.71）。
	StartPlanAccountConcurrency = max(1, envInt("ZCODE_START_ACCOUNT_CONCURRENCY", 3))
	StartPlanAddressConcurrency = max(1, envInt("ZCODE_START_ADDRESS_CONCURRENCY", 6))
	StartPlanGateWaitSeconds    = max(5, envInt("ZCODE_START_GATE_WAIT_SECONDS", 120))

	// Start Plan 進程級併發 hold（對齊 magpie BUSY_N=5 / 60s / 3min）：
	// 1s 重試仍被 3008/3009/3010 拒絕的持續併發上限累計達 N 次後，
	// 全進程暫停發送 Start Plan（JWT）請求 Hold 秒，避免邊緣防火牆 405。
	StartPlanBusyHoldN      = max(1, envInt("ZCODE_START_BUSY_HOLD_N", 5))
	StartPlanBusyWindowSecs = max(1, envInt("ZCODE_START_BUSY_WINDOW_SECONDS", 60))
	StartPlanBusyHoldSecs   = max(1, envInt("ZCODE_START_BUSY_HOLD_SECONDS", 180))

	// ClaimRefreshInterval 背景套餐補領輪詢間隔（秒，預設 30 分鐘；0 表示關閉）。
	ClaimRefreshInterval = max(0, envInt("ZCODE_CLAIM_REFRESH_INTERVAL", 1800))

	// EgressProbeInterval 匿名出口健康巡檢間隔（秒，0=關閉）；Workers 併發上限。
	EgressProbeInterval = max(0, envInt("ZCODE_EGRESS_PROBE_INTERVAL", 600))
	EgressProbeWorkers  = max(1, envInt("ZCODE_EGRESS_PROBE_WORKERS", 4))

	// DualCredentialDegrade 允許同時具備 JWT（Start Plan）與 API Key（Coding Plan）
	// 的帳號在 Start Plan 併發拒絕時，以同號 API Key 通道完成本次請求。
	// 預設關閉：兩條通道的額度與錯誤碼族不同，需管理者明確開啟。
	DualCredentialDegrade = envBool("ZCODE_DUAL_CREDENTIAL_DEGRADE", false)

	// AppVersion 供 /meta 与后台展示；-go 后缀标识运行时版本。
	// Release 建置會以 -ldflags -X 注入 tag 版本。
	AppVersion = "2.10.0-go"
	// Commit 是建置時注入的 git commit 短 SHA；本機 go build 留空。
	Commit = ""
)

// PlatformName 对齐官方客户端的 process.platform 取值（win32/darwin/linux）。
func PlatformName() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "darwin":
		return "darwin"
	default:
		return runtime.GOOS
	}
}

// ArchName 对齐 process.arch（x64/arm64）。
func ArchName() string {
	if runtime.GOARCH == "amd64" {
		return "x64"
	}
	return runtime.GOARCH
}

// ClientPlatform 官方客户端的 X-Platform 形态：linux-x64 / win32-x64 / darwin-arm64。
func ClientPlatform() string {
	return PlatformName() + "-" + ArchName()
}

// OsCategory 官方客户端的 X-Os-Category：windows / macos / linux。
func OsCategory() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	default:
		return "linux"
	}
}

var osReleaseOnce sync.Once

// OsRelease 官方客户端的 X-Os-Version（Node os.release()）：linux 为内核版本，
// windows 为 NT 版本号（10.0.26300）。环境变量 ZCODE_OS_VERSION 优先；
// 探测失败返回空串，调用方应跳过该头而非发送空值。
func OsRelease() string {
	if OsVersionOverride != "" {
		return OsVersionOverride
	}
	osReleaseOnce.Do(func() { osRelease = probeOsRelease() })
	return osRelease
}

// osReleaseProbe 按平台探测系统版本；实现在 os_release_*.go（构建标签分档）。

// ── 设备身份 ────────────────────────────────────────────────────────────────
var (
	deviceMidOnce sync.Once
	deviceMid     string
)

// DeviceMid 返回固定设备 UUID（首次调用时生成并持久化到 <DataDir>/device_mid.txt）。
// 对应 Python 版 settings._load_or_generate_device_mid：固定标识避免频繁更换被风控。
//
// 写盘失败必须留下痕迹：该值随每个上游请求送出并用于激活上报，落不了盘时
// 每次重启都会换一个（上游视为新装置）。这里不能静默——否则管理员只看到
// 「账号莫名被风控」，没有任何线索指向 DataDir 不可写。
//
// 用 stderr 而非 internal/web：web 包依赖本包，反向引用会成环。
func DeviceMid() string {
	deviceMidOnce.Do(func() {
		path := filepath.Join(DataDir, "device_mid.txt")
		if b, err := os.ReadFile(path); err == nil {
			if mid := strings.TrimSpace(string(b)); mid != "" {
				deviceMid = mid
				return
			}
		}
		mid := util.NewUUID()
		if err := os.MkdirAll(DataDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "[!] 设备指纹目录不可建（%s），本次使用临时指纹，重启后会变化: %v\n", DataDir, err)
		} else if err := os.WriteFile(path, []byte(mid), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "[!] 设备指纹写入失败（%s），本次使用临时指纹，重启后会变化: %v\n", path, err)
		}
		deviceMid = mid
	})
	return deviceMid
}

// newUUID 生成 UUIDv4（不引入第三方依赖）。
