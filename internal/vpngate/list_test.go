package vpngate

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"strings"
	"testing"

	"zcode2api/internal/cftrace"
)

func testConfig(cipher, auth string) []byte {
	cfg := "client\nproto tcp\nremote 219.100.37.199 443\n" +
		"cipher " + cipher + "\nauth " + auth + "\n" +
		"<ca>\ntest\n</ca>\n<cert>\ntest\n</cert>\n<key>\ntest\n</key>\n"
	return []byte(cfg)
}

func testListBytes(t *testing.T, rows [][]string) []byte {
	t.Helper()
	var b strings.Builder
	for _, row := range rows {
		var buf strings.Builder
		w := csv.NewWriter(&buf)
		if err := w.Write(row); err != nil {
			t.Fatal(err)
		}
		w.Flush()
		b.WriteString(buf.String())
	}
	return []byte(b.String())
}

func TestParseListAndCompatibility(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(testConfig("AES-128-CBC", "SHA1"))
	withTLSAuth := base64.StdEncoding.EncodeToString(append([]byte("tls-auth ta.key 1\n"), testConfig("AES-128-CBC", "SHA1")...))
	badCipher := base64.StdEncoding.EncodeToString(testConfig("BF-CBC", "SHA1"))

	rows := [][]string{
		{"*vpn_servers"},
		{"#HostName,IP,Score,Ping,Speed,CountryLong,CountryShort,NumVpnSessions,Uptime,TotalUsers,TotalTraffic,LogType,Operator,Message,OpenVPN_ConfigData_Base64"},
		{"public-vpn-1", "219.100.37.199", "100", "10", "1000", "Japan", "JP", "50", "1", "1", "1", "2weeks", "op", "", good},
		{"public-vpn-2", "219.100.37.200", "200", "5", "2000", "Japan", "JP", "50", "1", "1", "1", "2weeks", "op", "", good},
		{"public-vpn-3", "1.2.3.4", "300", "1", "3000", "USA", "US", "50", "1", "1", "1", "2weeks", "op", "", withTLSAuth},
		{"public-vpn-4", "1.2.3.5", "300", "1", "3000", "USA", "US", "50", "1", "1", "1", "2weeks", "op", "", badCipher},
	}
	list, err := parseList(testListBytes(t, rows))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("應解析 4 筆，實際 %d", len(list))
	}
	if !Compatible(list[0]) || !Compatible(list[1]) {
		t.Fatal("AES-128-CBC / SHA1 的 TCP 節點應相容")
	}
	if Compatible(list[2]) || Compatible(list[3]) {
		t.Fatal("tls-auth 與 BF-CBC 節點應被排除")
	}

	cands := Candidates(list, "JP", "", 0, 10)
	if len(cands) != 2 || cands[0].IP != "219.100.37.200" {
		t.Fatalf("應按 ping 排序：%v", cands)
	}
	if got := Candidates(list, "JP", "219.100.37.199", 0, 10); len(got) != 1 || got[0].IP != "219.100.37.199" {
		t.Fatalf("指定節點篩選不符：%v", got)
	}
	countries := Countries(list)
	if len(countries) != 1 || countries[0].Code != "JP" || countries[0].Servers != 2 || countries[0].BestPingMs != 5 {
		t.Fatalf("國家統計不符：%+v", countries)
	}
}

func TestParseTrace(t *testing.T) {
	raw := "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n" +
		"fl=123\r\nip=104.28.211.105\r\nloc=JP\r\ncolo=NRT\r\nwarp=on\r\n"
	res := cftrace.ParseTrace(raw)
	if res.Loc != "JP" || res.IP != "104.28.211.105" || res.Colo != "NRT" {
		t.Fatalf("trace 解析不符: %+v", res)
	}
	chunked := "1a\r\nfl=123\r\nip=1.2.3.4\r\nloc=US\r\n\r\n"
	res = cftrace.ParseTrace(chunked)
	if res.Loc != "US" || res.IP != "1.2.3.4" {
		t.Fatalf("chunked trace 解析不符: %+v", res)
	}
}

func TestHelperFactoryRequiresCountry(t *testing.T) {
	m := NewManager(nil)
	if _, _, err := m.HelperFactory(context.Background(), "", "", "162.159.198.2:443"); err == nil {
		t.Fatal("未指定國家應回報錯誤")
	}
}
