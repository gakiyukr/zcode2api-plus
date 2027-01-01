package proxy

import (
	"strings"
	"testing"
	"time"
)

func TestProxyHealthScoreAndSort(t *testing.T) {
	good := "http://user:secret@1.2.3.4:8080"
	bad := "http://5.6.7.8:8080"
	RecordHealth(good, true, 80*time.Millisecond, "US", false)
	RecordHealth(bad, false, 2*time.Second, "", false)
	RecordHealth(bad, false, 2*time.Second, "", false)
	h := HealthSnapshot(good)
	if h.Score != 0 || h.URL != "http://1.2.3.4:8080" || h.Country != "US" {
		t.Fatalf("健康快照不符: %+v", h)
	}
	if HealthSnapshot(bad).Score != 2 {
		t.Fatalf("兩次失敗應記 2 分: %+v", HealthSnapshot(bad))
	}
	sorted := SortedByHealth([]string{bad, good})
	if sorted[0] != good {
		t.Fatalf("健康線路應排最前: %v", sorted)
	}
}

func TestParseSubscriptionPlainAndClash(t *testing.T) {
	plain := "# subscription\nsocks5://1.1.1.1:1080\nhttp://2.2.2.2:8080\nsocks5://1.1.1.1:1080\ninvalid-line\n"
	got, err := ParseSubscription(strings.NewReader(plain))
	if err != nil || len(got) != 2 {
		t.Fatalf("純文字訂閱解析不符: %v %v", got, err)
	}
	clash := `proxies:
  - name: "node-a"
    type: socks5
    server: 3.3.3.3
    port: 1080
    username: "u"
    password: "p"
  - name: "node-b"
    type: http
    server: 4.4.4.4
    port: 8080
`
	got2, err := ParseSubscription(strings.NewReader(clash))
	want := map[string]bool{"socks5://u:p@3.3.3.3:1080": true, "http://4.4.4.4:8080": true}
	if err != nil || len(got2) != 2 || !want[got2[0]] || !want[got2[1]] {
		t.Fatalf("Clash 訂閱解析不符: %v %v", got2, err)
	}
}

func TestPrefilterTCPRejectsBadURL(t *testing.T) {
	if err := PrefilterTCP("not-a-url", time.Second); err == nil {
		t.Fatal("非法代理 URL 應被預篩拒絕")
	}
}
