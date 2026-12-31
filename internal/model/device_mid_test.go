package model

import "testing"

func TestDeviceMidResolverOverride(t *testing.T) {
	acc := Create(ProviderZai, "resolver", "h.p.s")
	derived := acc.DeviceMid()
	if derived == "" {
		t.Fatal("預設 device_mid 不應為空")
	}

	SetDeviceMidResolver(func(accountID string) string {
		if accountID == acc.ID {
			return "override-mid"
		}
		return ""
	})
	t.Cleanup(func() { SetDeviceMidResolver(nil) })

	if got := acc.DeviceMid(); got != "override-mid" {
		t.Fatalf("帳號級覆蓋應優先: %q", got)
	}
	other := Create(ProviderZai, "other", "x.y.z")
	if got := other.DeviceMid(); got == "override-mid" || got == "" {
		t.Fatalf("未命中覆蓋的帳號應維持派生值: %q", got)
	}
}
