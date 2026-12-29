package vpngate

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	minivpnconfig "github.com/ooni/minivpn/pkg/config"
	minivpntunnel "github.com/ooni/minivpn/pkg/tunnel"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"zcode2api/internal/cftrace"
	"zcode2api/internal/localsocks"
)

// Status 是 VPN Gate 隧道的執行期狀態。
type Status struct {
	State       string `json:"state"`
	LastError   string `json:"last_error,omitempty"`
	ServerIP    string `json:"server_ip,omitempty"`
	Country     string `json:"country,omitempty"`
	ExitCountry string `json:"exit_country,omitempty"`
	ExitIP      string `json:"exit_ip,omitempty"`
}

// Tunnel 是一條 VPN Gate 出口：OpenVPN 隧道 + userspace netstack + 本機 SOCKS5。
type Tunnel struct {
	country string
	server  string
	list    []Server

	listener net.Listener
	socks    *localsocks.Server

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.RWMutex
	state       string
	lastError   string
	serverIP    string
	countryCode string
	exitCountry string
	exitIP      string
	tunNet      *netstack.Net
	// session 保存目前的 OpenVPN 隧道、netstack 與關閉函式，直到隧道中斷或 stop。
	session *vpnSession
}

type vpnSession struct {
	vtun   *minivpntunnel.TUN
	dev    tun.Device
	tunNet *netstack.Net
}

func (s *vpnSession) close() {
	if s == nil {
		return
	}
	if s.dev != nil {
		_ = s.dev.Close()
	}
	if s.vtun != nil {
		_ = s.vtun.Close()
	}
}

func newTunnel(country, server string, list []Server, ln net.Listener) *Tunnel {
	ctx, cancel := context.WithCancel(context.Background())
	t := &Tunnel{
		country:  strings.ToUpper(strings.TrimSpace(country)),
		server:   strings.TrimSpace(server),
		list:     list,
		listener: ln,
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		state:    "starting",
	}
	t.socks = localsocks.New(ln, t.dialThrough)
	return t
}

func (t *Tunnel) start() {
	go t.socks.Serve(t.ctx)
	go t.run()
}

func (t *Tunnel) stop() {
	t.cancel()
	t.socks.Close()
	t.mu.Lock()
	session := t.session
	t.session = nil
	t.tunNet = nil
	t.mu.Unlock()
	session.close()
	<-t.done
}

// WaitNet 等待隧道就緒並回傳使用者態網路堆疊（供前置通道中繼使用）。
func (t *Tunnel) WaitNet(ctx context.Context) (*netstack.Net, error) {
	for {
		t.mu.RLock()
		tunNet, state, lastErr := t.tunNet, t.state, t.lastError
		t.mu.RUnlock()
		if tunNet != nil && state == "connected" {
			return tunNet, nil
		}
		select {
		case <-ctx.Done():
			if lastErr != "" {
				return nil, fmt.Errorf("VPN Gate 隧道未就緒: %s", lastErr)
			}
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (t *Tunnel) dialThrough(ctx context.Context, network, address string) (net.Conn, error) {
	tunNet, err := t.WaitNet(ctx)
	if err != nil {
		return nil, err
	}
	return tunNet.DialContext(ctx, network, address)
}

func (t *Tunnel) status() Status {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return Status{
		State:       t.state,
		LastError:   t.lastError,
		ServerIP:    t.serverIP,
		Country:     t.countryCode,
		ExitCountry: t.exitCountry,
		ExitIP:      t.exitIP,
	}
}

func (t *Tunnel) setState(state, lastErr string) {
	t.mu.Lock()
	t.state = state
	if lastErr != "" {
		t.lastError = lastErr
	} else if state == "connected" {
		t.lastError = ""
	}
	t.mu.Unlock()
}

// VPN Gate 每次重撥會分配新的 tunnel IP，不能在重連間共用 netstack。
func (t *Tunnel) run() {
	defer close(t.done)
	attempt := 0
	for {
		if t.ctx.Err() != nil {
			t.setState("stopped", "")
			return
		}
		t.setState("connecting", "")
		if err := t.connect(attempt); err != nil {
			t.setState("error", err.Error())
			attempt++
			select {
			case <-t.ctx.Done():
				t.setState("stopped", "")
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}
		attempt++
		<-t.ctx.Done()
		t.mu.Lock()
		session := t.session
		t.session = nil
		t.tunNet = nil
		t.mu.Unlock()
		session.close()
		t.setState("stopped", "")
		return
	}
}

// connect 建立一次 OpenVPN 隧道並替換目前的 netstack。
func (t *Tunnel) connect(attempt int) error {
	ctx, cancel := context.WithTimeout(t.ctx, 12*time.Second)
	defer cancel()

	cands := Candidates(t.list, t.country, t.server, attempt, 1)
	if len(cands) == 0 {
		return fmt.Errorf("找不到相容的 VPN Gate 節點（國家=%s，節點=%s）", display(t.country), display(t.server))
	}
	srv := cands[0]
	cfgPath, err := writeTempConfig(srv.OpenVPNConfig)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(cfgPath) }()

	vpnCfg := minivpnconfig.NewConfig(
		minivpnconfig.WithConfigFile(cfgPath),
		minivpnconfig.WithLogger(vpnLogger{}),
	)
	vtun, err := minivpntunnel.Start(ctx, &net.Dialer{}, vpnCfg)
	if err != nil {
		return fmt.Errorf("VPN Gate OpenVPN 握手失敗（%s）: %w", srv.IP, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = vtun.Close()
		}
	}()

	host, _, err := net.SplitHostPort(vtun.LocalAddr().String())
	if err != nil {
		host = vtun.LocalAddr().String()
	}
	localIP, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil || !localIP.Is4() {
		return fmt.Errorf("VPN Gate 隧道 IP 無效: %q", vtun.LocalAddr().String())
	}
	dev, tunNet, err := netstack.CreateNetTUN(
		[]netip.Addr{localIP},
		[]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")},
		1500,
	)
	if err != nil {
		return fmt.Errorf("建立 VPN Gate 網路堆疊失敗: %w", err)
	}
	defer func() {
		if !ok {
			_ = dev.Close()
		}
	}()

	// 雙向搬運 IP 封包；每次複製切片，避免底層 buffer 重用造成競態。
	go func() {
		bufs := [][]byte{make([]byte, 16<<10)}
		sizes := make([]int, 1)
		for {
			n, err := dev.Read(bufs, sizes, 0)
			if err != nil {
				return
			}
			if n > 0 {
				pkt := append([]byte(nil), bufs[0][:sizes[0]]...)
				if _, err := vtun.Write(pkt); err != nil {
					return
				}
			}
		}
	}()
	go func() {
		buf := make([]byte, 16<<10)
		for {
			n, err := vtun.Read(buf)
			if err != nil {
				return
			}
			pkt := append([]byte(nil), buf[:n]...)
			if _, err := dev.Write([][]byte{pkt}, 0); err != nil {
				return
			}
		}
	}()

	sess := &vpnSession{vtun: vtun, dev: dev, tunNet: tunNet}
	t.mu.Lock()
	old := t.session
	t.session = sess
	t.tunNet = tunNet
	t.serverIP = srv.IP
	t.countryCode = srv.CountryShort
	t.mu.Unlock()
	old.close()
	ok = true

	probeCtx, probeCancel := context.WithTimeout(t.ctx, 12*time.Second)
	res, probeErr := cftrace.ViaNet(probeCtx, tunNet)
	probeCancel()
	if probeErr != nil {
		return fmt.Errorf("VPN Gate 隧道雙向通訊失敗（%s）: %w", srv.IP, probeErr)
	}
	t.mu.Lock()
	t.exitCountry = strings.ToUpper(res.Loc)
	t.exitIP = res.IP
	t.mu.Unlock()
	t.setState("connected", "")
	return nil
}

func writeTempConfig(cfg []byte) (string, error) {
	f, err := os.CreateTemp("", "vpngate-*.ovpn")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.Write(cfg); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func display(s string) string {
	if strings.TrimSpace(s) == "" {
		return "自動"
	}
	return s
}

type vpnLogger struct{}

func (vpnLogger) Debug(string)          {}
func (vpnLogger) Debugf(string, ...any) {}
func (vpnLogger) Info(string)           {}
func (vpnLogger) Infof(string, ...any)  {}
func (vpnLogger) Warn(string)           {}
func (vpnLogger) Warnf(string, ...any)  {}
