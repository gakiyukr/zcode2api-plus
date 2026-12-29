module zcode2api

go 1.26.0

// 依赖在对应里程碑落地时通过 go get 添加（本机未安装 Go，无法执行 go mod tidy）：
//   M0: modernc.org/sqlite        （纯 Go SQLite，无 CGo）
//   M4: github.com/go-rod/rod     （验证码求解，驱动 cloakbrowser 下载的 Chromium）
//   可选: github.com/joho/godotenv （.env 加载；也可自写约 30 行替代）

require (
	github.com/Diniboy1123/connect-ip-go v0.0.0-20261213152932-780f1c005fe0
	github.com/go-rod/rod v0.116.2
	github.com/ooni/minivpn v0.0.7
	github.com/quic-go/quic-go v0.66.0
	github.com/yosida95/uritemplate/v3 v3.0.2
	golang.org/x/net v0.56.0
	golang.org/x/sys v0.47.0
	golang.zx2c4.com/wireguard v0.0.0-20261024220952-b3bc704ef0ee
	modernc.org/sqlite v1.58.0
)

require (
	github.com/andybalholm/brotli v1.0.4 // indirect
	github.com/apex/log v1.9.0 // indirect
	github.com/dunglas/httpsfv v1.1.1 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/btree v1.1.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/klauspost/compress v1.15.15 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/quic-go/qpack v0.6.0 // indirect
	github.com/refraction-networking/utls v1.3.1 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/ysmood/fetchup v0.2.3 // indirect
	github.com/ysmood/goob v0.4.0 // indirect
	github.com/ysmood/got v0.40.0 // indirect
	github.com/ysmood/gson v0.7.3 // indirect
	github.com/ysmood/leakless v0.9.0 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/text v0.40.0 // indirect
	golang.org/x/time v0.7.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	gvisor.dev/gvisor v0.0.0-20250503011706-39ed1f5ac29c // indirect
	modernc.org/libc v1.75.6 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

replace github.com/ooni/minivpn => ./third_party/minivpn
