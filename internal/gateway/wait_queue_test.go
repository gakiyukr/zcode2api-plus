package gateway

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRequestQueueCapacityAndWake(t *testing.T) {
	q := NewRequestQueue(2)
	defer q.Close()
	ctx := context.Background()
	first := make(chan error, 1)
	go func() { first <- q.Wait(ctx, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond)
	second := make(chan error, 1)
	go func() { second <- q.Wait(ctx, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond)
	if q.Len() != 2 {
		t.Fatalf("應有 2 個等待者: %d", q.Len())
	}
	if err := q.Wait(ctx, 10*time.Millisecond); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("第三個應回 ErrQueueFull: %v", err)
	}
	q.Wake()
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("Wake 後應正常返回: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wake 未能喚醒第一個等待者")
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("Wake 後應正常返回: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wake 未能喚醒第二個等待者")
	}
}

func TestRequestQueueDeadlineAndCancel(t *testing.T) {
	q := NewRequestQueue(4)
	defer q.Close()
	start := time.Now()
	if err := q.Wait(context.Background(), 150*time.Millisecond); err != nil {
		t.Fatalf("到期應正常返回: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 120*time.Millisecond || elapsed > time.Second {
		t.Fatalf("等待時間不符: %v", elapsed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- q.Wait(ctx, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消應回 context.Canceled: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消未中斷等待")
	}
	if q.Len() != 0 {
		t.Fatalf("取消後應從佇列移除: %d", q.Len())
	}
}
