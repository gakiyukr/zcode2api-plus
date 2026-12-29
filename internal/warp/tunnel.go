package warp

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	connectip "github.com/Diniboy1123/connect-ip-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/yosida95/uritemplate/v3"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"zcode2api/internal/cftrace"
	"zcode2api/internal/localsocks"
	"zcode2api/internal/web"
)

const (
	tunnelMTU            = 1280
	keepalivePeriod      = 30 * time.Second
	initialPacketSize    = 1350
	reconnectDelay       = 2 * time.Second
	connectTimeout       = 20 * time.Second
	helperConnectTimeout = 120 * time.Second
	datagramHeadroom     = 1
	pumpShutdownGrace    = 2 * time.Second
	countryVerifyTries   = 3
)

// countryPresets 內建可指定出口國家的 IPv6 輔助端點（同 usque-app）。
// 這些位址是各國 IPv6 NAT64 輔助入口，先經此建立 WARP 工作階段，
// 再把同一條 QUIC 連線遷移到官方端點，讓 Cloudflare 保留該國出口。
var countryPresets = map[string]string{
	"us": "us.v6.free.orangesky.dev",
	"de": "de.v6.free.orangesky.dev",
	"fi": "fi.v6.free.orangesky.dev",
	"nl": "nl.v6.free.orangesky.dev",
	"gb": "gb.v6.free.orangesky.dev",
	"my": "my.v6.free.orangesky.dev",
}

// CountryCodes 回傳內建支援的出口國家代碼（小寫）。
func CountryCodes() []string {
	return []string{"us", "de", "fi", "nl", "gb", "my"}
}

// migratingPacketConn 讓 quic-go 以為自己一直連著 virtual 遠端位址，
// 實際 UDP 封包可切換送往 target（先用輔助端點建立工作階段，再切到官方端點）。
type migratingPacketConn struct {
	conn    *net.UDPConn
	virtual net.Addr

	mu     sync.RWMutex
	target *net.UDPAddr
}

func (m *migratingPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, _, err := m.conn.ReadFromUDP(p)
	if err != nil {
		return 0, nil, err
	}
	return n, m.virtual, nil
}

func (m *migratingPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	m.mu.RLock()
	target := m.target
	m.mu.RUnlock()
	return m.conn.WriteToUDP(p, target)
}

func (m *migratingPacketConn) Switch(target *net.UDPAddr) {
	m.mu.Lock()
	m.target = target
	m.mu.Unlock()
}

func (m *migratingPacketConn) Close() error                       { return m.conn.Close() }
func (m *migratingPacketConn) LocalAddr() net.Addr                { return m.conn.LocalAddr() }
func (m *migratingPacketConn) SetDeadline(t time.Time) error      { return m.conn.SetDeadline(t) }
func (m *migratingPacketConn) SetReadDeadline(t time.Time) error  { return m.conn.SetReadDeadline(t) }
func (m *migratingPacketConn) SetWriteDeadline(t time.Time) error { return m.conn.SetWriteDeadline(t) }
func (m *migratingPacketConn) SetReadBuffer(n int) error          { return m.conn.SetReadBuffer(n) }
func (m *migratingPacketConn) SetWriteBuffer(n int) error         { return m.conn.SetWriteBuffer(n) }

type tunnelSession struct {
	conn     *quic.Conn
	h3       *http3.Transport
	ipConn   *connectip.Conn
	pkt      *migratingPacketConn
	qtr      *quic.Transport
	udp      *net.UDPConn
	virtual  net.Addr
	official *net.UDPAddr
	extras   []func()
	// helperCleanup 釋放建立工作階段時使用的前置通道（如 VPN Gate）。
	helperCleanup func()
	cleanup       func()
}

func (s *tunnelSession) close() {
	if s == nil {
		return
	}
	s.releaseHelper()
	for _, fn := range s.extras {
		fn()
	}
	s.extras = nil
	if s.cleanup != nil {
		s.cleanup()
	}
}

// releaseHelper 在工作階段已遷移到官方端點後釋放前置通道。
func (s *tunnelSession) releaseHelper() {
	if s == nil || s.helperCleanup == nil {
		return
	}
	s.helperCleanup()
	s.helperCleanup = nil
}

// buildTLSConfig 以裝置私鑰與入網時取得的端點公鑰建立雙向 TLS 設定。
func buildTLSConfig(cfg *Config) (*tls.Config, error) {
	privDER, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cfg.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("解碼 WARP 私鑰失敗: %w", err)
	}
	privKey, err := x509.ParseECPrivateKey(privDER)
	if err != nil {
		return nil, fmt.Errorf("解析 WARP 私鑰失敗: %w", err)
	}
	block, _ := pem.Decode([]byte(cfg.EndpointPubKey))
	if block == nil {
		return nil, errors.New("WARP 端點公鑰格式無效")
	}
	pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("解析 WARP 端點公鑰失敗: %w", err)
	}
	peerPub, ok := pubAny.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("WARP 端點公鑰不是 ECDSA")
	}
	certDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(0),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}, &x509.Certificate{}, &privKey.PublicKey, privKey)
	if err != nil {
		return nil, fmt.Errorf("生成 WARP 用戶端憑證失敗: %w", err)
	}
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{certDER}, PrivateKey: privKey}},
		ServerName:   DefaultSNI,
		NextProtos:   []string{http3.NextProtoH3},
		// 官方端點使用自簽憑證；改以入網取得的公鑰釘選身分。
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("WARP 端點未提供憑證")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return err
			}
			got, ok := cert.PublicKey.(*ecdsa.PublicKey)
			if !ok {
				return errors.New("WARP 端點憑證不是 ECDSA")
			}
			if !got.Equal(peerPub) {
				return errors.New("WARP 端點公鑰與入網資訊不符")
			}
			return nil
		},
	}
	return tlsCfg, nil
}

// connectMASQUE 建立一條 Connect-IP over HTTP/3 工作階段。
// virtual 是 quic-go 認知的遠端位址；target 是實際送包的位址。
func connectMASQUE(ctx context.Context, cfg *Config, virtual, target, official *net.UDPAddr) (*tunnelSession, error) {
	tlsCfg, err := buildTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	network := "udp4"
	bindIP := net.IPv4zero
	if virtual.IP.To4() == nil {
		network = "udp6"
		bindIP = net.IPv6zero
	}
	udpConn, err := net.ListenUDP(network, &net.UDPAddr{IP: bindIP, Port: 0})
	if err != nil {
		return nil, fmt.Errorf("建立 WARP UDP socket 失敗: %w", err)
	}
	pkt := &migratingPacketConn{conn: udpConn, virtual: virtual, target: target}
	qtr := &quic.Transport{Conn: pkt, ConnectionIDLength: 20}
	quicCfg := &quic.Config{
		EnableDatagrams:   true,
		KeepAlivePeriod:   keepalivePeriod,
		InitialPacketSize: initialPacketSize,
	}
	conn, err := qtr.Dial(ctx, virtual, tlsCfg, quicCfg)
	if err != nil {
		_ = qtr.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("WARP QUIC 握手失敗: %w", err)
	}
	tr := &http3.Transport{
		EnableDatagrams: true,
		AdditionalSettings: map[uint64]uint64{
			0x276: 1,
		},
		DisableCompression: true,
	}
	hconn := tr.NewClientConn(conn)
	template := uritemplate.MustNew(ConnectURI)
	req, err := connectip.NewRequest(ctx, template)
	if err != nil {
		_ = tr.Close()
		_ = conn.CloseWithError(0, "connect-ip request failed")
		_ = qtr.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("建立 WARP Connect-IP 請求失敗: %w", err)
	}
	req.SetProtocol("cf-connect-ip")
	req.SetIgnoreExtendedConnect(true)
	req.Header().Set("User-Agent", "")
	ipConn, rsp, err := connectip.NewClientConn(hconn).Dial(req)
	if err != nil {
		_ = tr.Close()
		_ = conn.CloseWithError(0, "connect-ip dial failed")
		_ = qtr.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("WARP Connect-IP 握手失敗: %w", err)
	}
	if rsp != nil && rsp.StatusCode != http.StatusOK {
		_ = ipConn.Close()
		_ = tr.Close()
		_ = conn.CloseWithError(0, "connect-ip rejected")
		_ = qtr.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("WARP Connect-IP 被拒絕: HTTP %d", rsp.StatusCode)
	}
	ipConn.SetAllowAnyRoute(true)

	sess := &tunnelSession{conn: conn, h3: tr, ipConn: ipConn, pkt: pkt, qtr: qtr, udp: udpConn, virtual: virtual, official: official}
	sess.cleanup = func() {
		_ = ipConn.Close()
		_ = tr.Close()
		_ = conn.CloseWithError(0, "tunnel closed")
		_ = qtr.Close()
		_ = udpConn.Close()
	}
	return sess, nil
}

// HelperFactory 為「指定出口國家」模式建立臨時的前置通道（例如 VPN Gate）：
// 回傳本機 UDP 中繼位址（host:port）與釋放函式。WARP 工作階段經該中繼建立、
// 遷移到官方端點後即可釋放。
type HelperFactory func(ctx context.Context, country, helper, official string) (addr string, cleanup func(), err error)

// Tunnel 是一條 WARP 出口的執行期實例：擁有本機 SOCKS5 監聽器與自動重連迴圈。
type Tunnel struct {
	cfg     Config
	country string
	helper  string
	// helperFactory 非空時，指定國家模式改經外部前置通道建立工作階段。
	helperFactory HelperFactory

	listener net.Listener
	socks    *localsocks.Server

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.RWMutex
	state       string
	lastError   string
	exitCountry string
	exitIP      string
	tunNet      *netstack.Net

	helperAttempt int
}

func newTunnel(cfg Config, country, helper string, ln net.Listener, factory HelperFactory) *Tunnel {
	ctx, cancel := context.WithCancel(context.Background())
	t := &Tunnel{
		cfg:           cfg,
		country:       strings.ToLower(strings.TrimSpace(country)),
		helper:        strings.TrimSpace(helper),
		helperFactory: factory,
		listener:      ln,
		ctx:           ctx,
		cancel:        cancel,
		done:          make(chan struct{}),
		state:         "starting",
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
	<-t.done
}

// dialThrough 供本機 SOCKS5 使用：等隧道就緒後經 netstack 撥號。
func (t *Tunnel) dialThrough(ctx context.Context, network, address string) (net.Conn, error) {
	tunNet, err := t.waitReady(ctx)
	if err != nil {
		return nil, err
	}
	return tunNet.DialContext(ctx, network, address)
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

func (t *Tunnel) setExit(country, ip string) {
	t.mu.Lock()
	if country != "" {
		t.exitCountry = country
	}
	if ip != "" {
		t.exitIP = ip
	}
	t.mu.Unlock()
}

// Status 回傳隧道執行期狀態（供後台顯示）。
type Status struct {
	State       string `json:"state"`
	LastError   string `json:"last_error,omitempty"`
	ExitCountry string `json:"exit_country,omitempty"`
	ExitIP      string `json:"exit_ip,omitempty"`
}

func (t *Tunnel) status() Status {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return Status{State: t.state, LastError: t.lastError, ExitCountry: t.exitCountry, ExitIP: t.exitIP}
}

func (t *Tunnel) waitReady(ctx context.Context) (*netstack.Net, error) {
	for {
		t.mu.RLock()
		netStack := t.tunNet
		state := t.state
		lastErr := t.lastError
		t.mu.RUnlock()
		if netStack != nil && state == "connected" {
			return netStack, nil
		}
		select {
		case <-ctx.Done():
			if lastErr != "" {
				return nil, fmt.Errorf("WARP 隧道尚未就緒: %s", lastErr)
			}
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (t *Tunnel) run() {
	defer close(t.done)
	for {
		if t.ctx.Err() != nil {
			t.setState("stopped", "")
			return
		}
		t.setState("connecting", "")
		session, tunNet, tunDev, err := t.dial()
		if err != nil {
			t.setState("error", err.Error())
			if !sleepCtx(t.ctx, reconnectDelay) {
				t.setState("stopped", "")
				return
			}
			continue
		}
		t.mu.Lock()
		t.tunNet = tunNet
		t.mu.Unlock()

		pumpCtx, cancelPumps := context.WithCancel(t.ctx)
		errCh := make(chan error, 2)
		go func() {
			errCh <- pumpDeviceToIP(pumpCtx, tunDev, session.ipConn, tunnelMTU)
		}()
		go func() {
			errCh <- pumpIPToDevice(pumpCtx, session.ipConn, tunDev)
		}()

		if t.country != "" || t.helper != "" {
			if err := t.migrateAndVerify(pumpCtx, session, tunNet); err != nil {
				t.setState("error", err.Error())
				cancelPumps()
				session.close()
				_ = tunDev.Close()
				waitPump(errCh)
				if !sleepCtx(t.ctx, reconnectDelay) {
					t.setState("stopped", "")
					return
				}
				continue
			}
			// 已遷移到官方端點，前置通道（VPN Gate）不再需要。
			session.releaseHelper()
		} else {
			t.setState("connected", "")
			go t.probeExit(t.ctx, tunNet)
		}

		var runErr error
		select {
		case <-t.ctx.Done():
		case runErr = <-errCh:
		}
		cancelPumps()
		session.close()
		_ = tunDev.Close()
		waitPump(errCh)
		t.mu.Lock()
		t.tunNet = nil
		t.mu.Unlock()
		if t.ctx.Err() != nil {
			t.setState("stopped", "")
			return
		}
		if runErr != nil {
			t.setState("error", "WARP 連線中斷: "+runErr.Error())
		}
		if !sleepCtx(t.ctx, reconnectDelay) {
			t.setState("stopped", "")
			return
		}
	}
}

func (t *Tunnel) dial() (*tunnelSession, *netstack.Net, tun.Device, error) {
	budget := connectTimeout
	if t.helperFactory != nil && (t.country != "" || t.helper != "") {
		// 前置通道需先完成 OpenVPN 握手，再建立 MASQUE 並遷移，整體預算放寬。
		budget = helperConnectTimeout
	}
	ctx, cancel := context.WithTimeout(t.ctx, budget)
	defer cancel()

	localAddrs, dnsAddrs, err := t.netstackConfig()
	if err != nil {
		return nil, nil, nil, err
	}
	tunDev, tunNet, err := netstack.CreateNetTUN(localAddrs, dnsAddrs, tunnelMTU)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("建立 WARP 虛擬網卡失敗: %w", err)
	}

	var virtual, target, official *net.UDPAddr
	var helperCleanup func()
	switch {
	case t.helperFactory != nil && (t.country != "" || t.helper != ""):
		// 經外部前置通道（VPN Gate）建立工作階段：先在目標國家拉起 OpenVPN，
		// 再於本機起一個 UDP 中繼把 WARP 封包送進該通道。中繼走 IPv4 回環，
		// 因此官方端點取 IPv4。
		officialAddr, err := resolveEndpoint(t.cfg.EndpointV4, DefaultEndpointV4)
		if err != nil {
			_ = tunDev.Close()
			return nil, nil, nil, fmt.Errorf("WARP 官方端點無效: %w", err)
		}
		addr, cleanup, err := t.helperFactory(ctx, t.country, t.helper, officialAddr.String())
		if err != nil {
			_ = tunDev.Close()
			return nil, nil, nil, err
		}
		helperCleanup = cleanup
		helperAddr, err := net.ResolveUDPAddr("udp", addr)
		if err != nil || helperAddr == nil {
			helperCleanup()
			_ = tunDev.Close()
			return nil, nil, nil, fmt.Errorf("前置通道位址 %q 無效: %w", addr, err)
		}
		virtual, target, official = helperAddr, helperAddr, officialAddr
	case t.country != "" || t.helper != "":
		helpers, err := t.resolveHelpers(ctx)
		if err != nil {
			_ = tunDev.Close()
			return nil, nil, nil, err
		}
		helperAddr := helpers[t.helperAttempt%len(helpers)]
		t.helperAttempt++
		officialRaw, officialFallback := t.cfg.EndpointV6, DefaultEndpointV6
		if helperAddr.IP.To4() != nil {
			officialRaw, officialFallback = t.cfg.EndpointV4, DefaultEndpointV4
		}
		officialAddr, err := resolveEndpoint(officialRaw, officialFallback)
		if err != nil {
			_ = tunDev.Close()
			return nil, nil, nil, fmt.Errorf("WARP 官方端點無效: %w", err)
		}
		if (helperAddr.IP.To4() == nil) != (officialAddr.IP.To4() == nil) {
			_ = tunDev.Close()
			return nil, nil, nil, errors.New("WARP 輔助端點與官方端點必須使用相同位址族")
		}
		virtual, target, official = helperAddr, helperAddr, officialAddr
	default:
		raw := t.cfg.EndpointV4
		if strings.TrimSpace(raw) == "" {
			raw = t.cfg.EndpointV6
		}
		official, err = resolveEndpoint(raw, DefaultEndpointV4)
		if err != nil {
			_ = tunDev.Close()
			return nil, nil, nil, fmt.Errorf("WARP 端點無效: %w", err)
		}
		virtual, target = official, official
	}

	session, err := connectMASQUE(ctx, &t.cfg, virtual, target, official)
	if err != nil {
		if helperCleanup != nil {
			helperCleanup()
		}
		_ = tunDev.Close()
		return nil, nil, nil, err
	}
	session.helperCleanup = helperCleanup
	return session, tunNet, tunDev, nil
}

func (t *Tunnel) netstackConfig() ([]netip.Addr, []netip.Addr, error) {
	var local []netip.Addr
	for _, raw := range []string{t.cfg.IPv4, t.cfg.IPv6} {
		if addr, err := netip.ParseAddr(strings.TrimSpace(raw)); err == nil {
			local = append(local, addr)
		}
	}
	if len(local) == 0 {
		return nil, nil, errors.New("WARP 設定缺少隧道 IP 位址")
	}
	dns := []netip.Addr{
		netip.MustParseAddr("1.1.1.1"),
		netip.MustParseAddr("8.8.8.8"),
	}
	return local, dns, nil
}

func (t *Tunnel) resolveHelpers(ctx context.Context) ([]*net.UDPAddr, error) {
	helper := t.helper
	if helper == "" {
		host, ok := countryPresets[t.country]
		if !ok {
			return nil, fmt.Errorf("不支援的 WARP 出口國家: %s（內建支援 us/de/fi/nl/gb/my，或設定自訂輔助端點）", t.country)
		}
		helper = host
	}
	host, port := helper, DefaultPort
	if h, p, err := net.SplitHostPort(helper); err == nil {
		if n, convErr := net.LookupPort("udp", p); convErr == nil {
			host, port = h, n
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		return []*net.UDPAddr{{IP: ip, Port: port}}, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = errors.New("無可用 IP 記錄")
		}
		return nil, fmt.Errorf("解析 WARP 輔助端點 %s 失敗: %w", helper, err)
	}
	out := make([]*net.UDPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, &net.UDPAddr{IP: ip, Port: port})
	}
	return out, nil
}

func resolveEndpoint(raw, fallback string) (*net.UDPAddr, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = fallback
	}
	ip := net.ParseIP(raw)
	if ip == nil {
		return nil, fmt.Errorf("無法解析端點 %q", raw)
	}
	return &net.UDPAddr{IP: ip, Port: DefaultPort}, nil
}

// migrateAndVerify 把工作階段從輔助端點遷移到官方端點，並核對出口國家。
// Cloudflare WARP 端點在 transport parameter 關閉了 QUIC 主動遷移
// （AddPath 會回 server disabled connection migration），因此改在封包層
// 切換實際目的地：quic-go 仍以為遠端是輔助端點，但封包直接送往官方端點，
// Cloudflare 會把同一條連線的新來源視為路徑變更而保留原出口國家。
func (t *Tunnel) migrateAndVerify(ctx context.Context, session *tunnelSession, tunNet *netstack.Net) error {
	if session.official == nil {
		return errors.New("缺少官方 WARP 端點")
	}
	// 給 Cloudflare 一點時間完成工作階段與出口指派，再切換封包目的地。
	if !sleepCtx(ctx, 300*time.Millisecond) {
		return ctx.Err()
	}
	session.pkt.Switch(session.official)
	expected := t.country
	started := time.Now()
	var lastErr error
	for i := 0; i < countryVerifyTries; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		ip, loc, _, err := traceViaTun(attemptCtx, tunNet)
		cancel()
		if err == nil && loc != "" {
			if expected == "" || strings.EqualFold(loc, expected) {
				t.setExit(strings.ToUpper(loc), ip)
				t.setState("connected", "")
				web.Ok("warp", fmt.Sprintf("WARP 路徑遷移完成，出口 %s（%s，耗時 %.1fs）", strings.ToUpper(loc), ip, time.Since(started).Seconds()))
				return nil
			}
			return fmt.Errorf("WARP 出口國家不符: 期望 %s，實際 %s", strings.ToUpper(expected), strings.ToUpper(loc))
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = errors.New("WARP 出口核對未取得國家")
		}
		web.Warn("warp", fmt.Sprintf("WARP 路徑遷移第 %d 次核對失敗: %v", i+1, lastErr))
		if !sleepCtx(ctx, 500*time.Millisecond) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("WARP 出口國家核對失敗: %w", lastErr)
}

func (t *Tunnel) probeExit(ctx context.Context, tunNet *netstack.Net) {
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ip, loc, _, err := traceViaTun(probeCtx, tunNet)
	if err == nil {
		t.setExit(strings.ToUpper(loc), ip)
	}
}

// traceViaTun 經由隧道查詢 Cloudflare trace，回傳出口 IP 與國家代碼。
func traceViaTun(ctx context.Context, tunNet *netstack.Net) (ip, loc, colo string, err error) {
	res, err := cftrace.ViaNet(ctx, tunNet)
	if err != nil {
		return "", "", "", err
	}
	return res.IP, res.Loc, res.Colo, nil
}

func pumpDeviceToIP(ctx context.Context, dev tun.Device, ipConn *connectip.Conn, mtu int) error {
	buf := make([]byte, mtu+datagramHeadroom)
	sizes := make([]int, 1)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := dev.Read([][]byte{buf[datagramHeadroom:]}, sizes, 0)
		if err != nil {
			return fmt.Errorf("讀取 WARP 虛擬網卡失敗: %w", err)
		}
		if n == 0 {
			continue
		}
		icmp, err := ipConn.WritePacketBuffer(buf, datagramHeadroom, sizes[0])
		if err != nil {
			return fmt.Errorf("寫入 WARP 隧道失敗: %w", err)
		}
		if len(icmp) > 0 {
			if _, err := dev.Write([][]byte{icmp}, 0); err != nil {
				return fmt.Errorf("寫回 ICMP 失敗: %w", err)
			}
		}
	}
}

func pumpIPToDevice(ctx context.Context, ipConn *connectip.Conn, dev tun.Device) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		pkt, err := ipConn.ReadPacketZeroCopy()
		if err != nil {
			return fmt.Errorf("讀取 WARP 隧道失敗: %w", err)
		}
		if _, err := dev.Write([][]byte{pkt}, 0); err != nil {
			return fmt.Errorf("寫入 WARP 虛擬網卡失敗: %w", err)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// waitPump 等待 pump goroutine 結束，但最多等 pumpShutdownGrace；
// 部分平台關閉虛擬網卡未必立刻喚醒阻塞中的 Read，不能無限等待。
func waitPump(errCh <-chan error) {
	timer := time.NewTimer(pumpShutdownGrace)
	defer timer.Stop()
	select {
	case <-errCh:
	case <-timer.C:
	}
}
