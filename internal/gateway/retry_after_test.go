package gateway

import (
	"net/http"
	"testing"
	"time"

	"zcode2api/internal/model"
)

func TestRetryAfterDuration(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{"Retry-After-Ms": []string{"2500"}}, 2500 * time.Millisecond},
		{http.Header{"Retry-After": []string{"7"}}, 7 * time.Second},
		{http.Header{"Retry-After": []string{"999"}}, maxRetryAfter},
		{http.Header{"Retry-After": []string{now.Add(3 * time.Second).UTC().Format(http.TimeFormat)}}, 3 * time.Second},
		{http.Header{"Retry-After": []string{"invalid"}}, 0},
		{nil, 0},
	}
	for _, tc := range cases {
		if got := RetryAfterDuration(tc.h, now); got != tc.want {
			t.Fatalf("RetryAfterDuration(%v)=%v, want %v", tc.h, got, tc.want)
		}
	}
}

func TestIsModelOverload(t *testing.T) {
	if !IsModelOverload(529, "") || !IsModelOverload(200, `{"code":1305}`) ||
		!IsModelOverload(500, `{"type":"overloaded_error"}`) {
		t.Fatal("應辨識 529 / 1305 / overloaded_error")
	}
	if IsModelOverload(503, `{"msg":"unavailable"}`) {
		t.Fatal("普通 503 不應視為模型過載")
	}
}

func TestModelOverloadHonorsRetryAfterMs(t *testing.T) {
	f := newFixture(t)
	if _, err := f.st.AddAccount(model.ProviderZai, "overload", "header.payload.sig"); err != nil {
		t.Fatal(err)
	}
	f.eng.BusyRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	attempts := 0
	f.respond = func(n int, r *http.Request) (int, http.Header, string) {
		attempts++
		if attempts == 1 {
			return 529, http.Header{"Retry-After-Ms": []string{"1"}}, `{"type":"overloaded_error","message":"model overloaded"}`
		}
		sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"output_tokens\":0}}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		h := http.Header{}
		h.Set("Content-Type", "text/event-stream")
		return 200, h, sse
	}
	status, _ := f.post(t, msgBody(), "sk-test")
	if status != http.StatusOK || attempts != 2 {
		t.Fatalf("529 應同號重試一次後成功: status=%d attempts=%d", status, attempts)
	}
}
