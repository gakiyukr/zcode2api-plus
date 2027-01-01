package captcha

import (
	"context"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zcode2api/internal/config"
)

// CPUGovernor 依宿主 CPU 使用率動態調整驗證碼並發上限，避免解題把
// 反代主流程的 CPU 打滿（對齊 TriDefender/zcode-api captcha-cpu-governor）。
// LimitPercent<=0 或 >=100 時不限速（仍可作為並發上限）。
type CPUGovernor struct {
	LimitPercent     float64
	Hysteresis       float64
	MinConcurrency   int
	MaxConcurrency   int
	Interval         time.Duration
	MaxEffectiveSize int // pool 實際 worker 數；為 0 時以 MaxConcurrency 為準

	enabled     bool
	mu          sync.Mutex
	concurrency int
	inFlight    atomic.Int32
	cpuPercent  atomic.Uint64 // math.Float64bits
	throttled   atomic.Bool
	started     bool
	stop        chan struct{}
	stopOnce    sync.Once
}

// NewCPUGovernor 依環境變數建立調速器；ZCODE_CAPTCHA_CPU_LIMIT_PCT 預設 100（不限速）。
func NewCPUGovernor(poolSize int) *CPUGovernor {
	limit := config.CaptchaCPULimitPercent
	step := 15
	minC := 1
	maxC := poolSize
	if maxC < 1 {
		maxC = 1
	}
	concurrency := maxC
	enabled := limit > 0 && limit < 100
	if enabled {
		concurrency = max(minC, min(maxC, step))
	}
	return &CPUGovernor{
		enabled:          enabled,
		LimitPercent:     limit,
		Hysteresis:       15,
		MinConcurrency:   minC,
		MaxConcurrency:   maxC,
		Interval:         2 * time.Second,
		MaxEffectiveSize: poolSize,
		concurrency:      concurrency,
		stop:             make(chan struct{}),
	}
}

// Concurrency 回傳目前允許的並發解題數。
func (g *CPUGovernor) Concurrency() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.concurrency
}

// CPUPercent 回傳最近一次讀取到的宿主 CPU 使用率（0-100）。
func (g *CPUGovernor) CPUPercent() float64 {
	if g == nil {
		return 0
	}
	return math.Float64frombits(g.cpuPercent.Load())
}

// Snapshot 回傳調速器狀態（供後台／測試觀察）。
func (g *CPUGovernor) Snapshot() map[string]any {
	if g == nil {
		return nil
	}
	return map[string]any{
		"cpu_percent":   g.CPUPercent(),
		"limit_percent": g.LimitPercent,
		"concurrency":   g.Concurrency(),
		"in_flight":     int(g.inFlight.Load()),
		"throttled":     g.throttled.Load(),
	}
}

// Acquire 取得一個解題並發配額；超過目前調速上限時等待至有空位、ctx 取消或停止。
func (g *CPUGovernor) Acquire(ctx context.Context) error {
	if g == nil || !g.enabled {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-g.stopChan():
			return context.Canceled
		default:
		}
		g.mu.Lock()
		limit := g.concurrency
		if int(g.inFlight.Load()) < limit {
			g.inFlight.Add(1)
			g.mu.Unlock()
			return nil
		}
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-g.stopChan():
			return context.Canceled
		case <-ticker.C:
		}
	}
}

// Release 歸還解題並發配額。
func (g *CPUGovernor) Release() {
	if g == nil {
		return
	}
	g.inFlight.Add(-1)
}

// Start 啟動背景 CPU 採樣迴圈（重複呼叫無害）。
func (g *CPUGovernor) Start() {
	if g == nil || !g.enabled {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.started {
		return
	}
	g.started = true
	g.stop = make(chan struct{})
	g.stopOnce = sync.Once{}
	go g.loop()
}

func (g *CPUGovernor) stopChan() chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stop
}

// Stop 停止背景採樣並放行所有等待者。
func (g *CPUGovernor) Stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	stop, once, started := g.stop, &g.stopOnce, g.started
	g.started = false
	g.mu.Unlock()
	if started {
		once.Do(func() { close(stop) })
	}
}

type cpuCounters struct {
	idle  float64
	total float64
}

// readProcStat 直接讀 /proc/stat 宿主刻度（Linux 快速路徑）。
func readProcStat() (cpuCounters, bool) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuCounters{}, false
	}
	line := ""
	if i := strings.IndexByte(string(b), '\n'); i >= 0 {
		line = string(b[:i])
	} else {
		line = string(b)
	}
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuCounters{}, false
	}
	var total float64
	for _, f := range fields[1:] {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return cpuCounters{}, false
		}
		total += v
	}
	idle, _ := strconv.ParseFloat(fields[4], 64) // idle；iowait 不計入空閒
	return cpuCounters{idle: idle, total: total}, true
}

func (g *CPUGovernor) loop() {
	stop := g.stopChan()
	prev, ok := readProcStat()
	interval := g.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			cur, ok2 := readProcStat()
			if ok && ok2 && cur.total > prev.total {
				busy := 100 * (1 - (cur.idle-prev.idle)/(cur.total-prev.total))
				if busy < 0 {
					busy = 0
				}
				if busy > 100 {
					busy = 100
				}
				g.cpuPercent.Store(math.Float64bits(busy))
				g.Tick(busy)
			}
			prev, ok = cur, ok2
		}
	}
}

// Tick 依 CPU 使用率以步長 15 調整並發上限（含滯回區間與 0.8~1.2 jitter）。
func (g *CPUGovernor) Tick(cpuPercent float64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	limit := g.LimitPercent
	if limit > 0 && limit < 100 {
		switch {
		case cpuPercent > limit:
			g.concurrency = max(g.MinConcurrency, g.concurrency-15)
			g.throttled.Store(true)
		case cpuPercent < limit-g.Hysteresis:
			ceiling := g.MaxConcurrency
			if g.MaxEffectiveSize > 0 && g.MaxEffectiveSize < ceiling {
				ceiling = g.MaxEffectiveSize
			}
			g.concurrency = min(ceiling, g.concurrency+15)
			if g.concurrency >= ceiling {
				g.throttled.Store(false)
			}
		}
	}
	return g.concurrency
}
