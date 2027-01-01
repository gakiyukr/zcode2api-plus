package gateway

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// DefaultMaxQueuedRequests 等待佇列容量上限（對齊 7sen1ot gateway_queue）。
const DefaultMaxQueuedRequests = 1024

// ErrQueueFull 等待併發槽位的請求數已達上限。
var ErrQueueFull = errors.New("请求等待队列已满")

type queueWaiter struct {
	ctx      context.Context
	deadline time.Time
	ch       chan struct{}
	once     sync.Once
}

func (w *queueWaiter) signal() { w.once.Do(func() { close(w.ch) }) }

// RequestQueue 有界等待佇列：單一 dispatcher 統一處理槽位釋放通知與到期計時，
// 替代每個請求各自 time.After 的無界等待；取消的請求立即從佇列移除。
type RequestQueue struct {
	mu       sync.Mutex
	capacity int
	waiters  []*queueWaiter
	wake     chan struct{}
	stop     chan struct{}
	once     sync.Once
}

// NewRequestQueue 建立等待佇列；capacity<=0 時回退預設值。
func NewRequestQueue(capacity int) *RequestQueue {
	if capacity <= 0 {
		capacity = DefaultMaxQueuedRequests
	}
	return &RequestQueue{
		capacity: capacity,
		wake:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
	}
}

// Wake 通知 dispatcher 有槽位釋放，立即喚醒所有等待者重新競爭。
func (q *RequestQueue) Wake() {
	if q == nil {
		return
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Len 回傳目前排隊中的請求數。
func (q *RequestQueue) Len() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.waiters)
}

// Wait 排隊等待至 delay 到期、槽位釋放、或 ctx 取消。
// 佇列已滿時立即回 ErrQueueFull。
func (q *RequestQueue) Wait(ctx context.Context, delay time.Duration) error {
	if q == nil || delay <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	q.once.Do(func() { go q.dispatch() })

	w := &queueWaiter{ctx: ctx, deadline: time.Now().Add(delay), ch: make(chan struct{})}
	q.mu.Lock()
	if len(q.waiters) >= q.capacity {
		q.mu.Unlock()
		return ErrQueueFull
	}
	q.waiters = append(q.waiters, w)
	q.mu.Unlock()
	defer q.remove(w)

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-q.stop:
		return context.Canceled
	case <-w.ch:
		return nil
	}
}

func (q *RequestQueue) remove(w *queueWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.waiters, w); i >= 0 {
		q.waiters = slices.Delete(q.waiters, i, i+1)
	}
}

// Close 停止 dispatcher 並喚醒所有等待者（關機／測試用）。
func (q *RequestQueue) Close() {
	if q == nil {
		return
	}
	q.once.Do(func() {})
	select {
	case <-q.stop:
		return
	default:
		close(q.stop)
	}
	q.mu.Lock()
	for _, w := range q.waiters {
		w.signal()
	}
	q.waiters = nil
	q.mu.Unlock()
}

func (q *RequestQueue) dispatch() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-q.stop:
			return
		case <-q.wake:
			q.mu.Lock()
			for _, w := range q.waiters {
				w.signal()
			}
			q.mu.Unlock()
		case <-ticker.C:
			now := time.Now()
			q.mu.Lock()
			remaining := q.waiters[:0]
			for _, w := range q.waiters {
				if !now.Before(w.deadline) {
					w.signal()
				} else if w.ctx.Err() == nil {
					remaining = append(remaining, w)
				}
			}
			q.waiters = remaining
			q.mu.Unlock()
		}
	}
}
