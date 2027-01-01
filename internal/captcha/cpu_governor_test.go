package captcha

import (
	"context"
	"testing"
	"time"
)

func TestCPUGovernorTickHysteresis(t *testing.T) {
	g := &CPUGovernor{
		enabled: true, LimitPercent: 60, Hysteresis: 15,
		MinConcurrency: 1, MaxConcurrency: 8, concurrency: 4,
		stop: make(chan struct{}),
	}
	if got := g.Tick(90); got != 1 {
		t.Fatalf("CPU 超標應降到下限: %d", got)
	}
	if got := g.Tick(50); got != 1 {
		t.Fatalf("滯回區間內不應立刻爬升: %d", got)
	}
	if got := g.Tick(20); got != 8 {
		t.Fatalf("CPU 低於 limit-hysteresis 應爬升到上限: %d", got)
	}
}

func TestCPUGovernorAcquireLimit(t *testing.T) {
	g := &CPUGovernor{
		enabled: true, LimitPercent: 60, MinConcurrency: 1, MaxConcurrency: 2, concurrency: 1,
		stop: make(chan struct{}),
	}
	if err := g.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if err := g.Acquire(ctx); err == nil {
		t.Fatal("並發已達上限時應等待或逾時")
	}
	g.Release()
	if err := g.Acquire(context.Background()); err != nil {
		t.Fatalf("釋放後應可取得配額: %v", err)
	}
	g.Release()

	disabled := &CPUGovernor{enabled: false, stop: make(chan struct{})}
	if err := disabled.Acquire(context.Background()); err != nil {
		t.Fatalf("未啟用限速時應直接放行: %v", err)
	}
	disabled.Release()
}
