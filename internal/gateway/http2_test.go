package gateway

import (
	"net/http"
	"testing"

	"zcode2api/internal/config"
)

func TestDefaultUpstreamClientHTTP2Switch(t *testing.T) {
	old := config.UpstreamHTTP2
	t.Cleanup(func() { config.UpstreamHTTP2 = old })

	config.UpstreamHTTP2 = false
	tr := defaultUpstreamClient().Transport.(*http.Transport)
	if tr.ForceAttemptHTTP2 {
		t.Fatal("ZCODE_UPSTREAM_HTTP2=false 時不應 ForceAttemptHTTP2")
	}
	if tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 {
		t.Fatalf("ZCODE_UPSTREAM_HTTP2=false 時應以空 TLSNextProto 關閉 h2: %#v", tr.TLSNextProto)
	}

	config.UpstreamHTTP2 = true
	tr = defaultUpstreamClient().Transport.(*http.Transport)
	if !tr.ForceAttemptHTTP2 || tr.TLSNextProto != nil {
		t.Fatalf("ZCODE_UPSTREAM_HTTP2=true 時應恢復預設 h2: force=%v tlsNextProto=%v", tr.ForceAttemptHTTP2, tr.TLSNextProto)
	}
}
