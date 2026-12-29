// Package localsocks 提供只監聽本機的無認證 SOCKS5 伺服器（僅 CONNECT），
// 讓 WARP / VPN Gate 等內建出口以 socks5h://127.0.0.1:port 形式接上既有的帳號代理機制。
package localsocks

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// DialFunc 由呼叫方提供實際撥號（通常是隧道的 netstack）。
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Server 是一個本機 SOCKS5 監聽器。
type Server struct {
	ln   net.Listener
	dial DialFunc

	connMu sync.Mutex
	conns  map[net.Conn]struct{}
}

// New 建立伺服器；ln 的所有權移交給 Server（Close 會關閉它）。
func New(ln net.Listener, dial DialFunc) *Server {
	return &Server{ln: ln, dial: dial, conns: make(map[net.Conn]struct{})}
}

// Serve 開始接受連線，直到監聽器關閉或 ctx 結束。
func (s *Server) Serve(ctx context.Context) {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.connMu.Lock()
		s.conns[conn] = struct{}{}
		s.connMu.Unlock()
		go func() {
			defer func() {
				_ = conn.Close()
				s.connMu.Lock()
				delete(s.conns, conn)
				s.connMu.Unlock()
			}()
			_ = s.handle(ctx, conn)
		}()
	}
}

// Close 關閉監聽器與所有在途連線。
func (s *Server) Close() {
	if s.ln != nil {
		_ = s.ln.Close()
	}
	s.connMu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.connMu.Unlock()
}

func (s *Server) handle(parent context.Context, conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return err
	}
	if hdr[0] != 0x05 {
		return errors.New("不支援的 SOCKS 版本")
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return err
	}

	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil {
		return err
	}
	if req[0] != 0x05 {
		return errors.New("不支援的 SOCKS 版本")
	}
	if req[1] != 0x01 {
		_, _ = conn.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return errors.New("只支援 SOCKS5 CONNECT")
	}
	var host string
	switch req[3] {
	case 0x01:
		b := make([]byte, 4)
		if _, err := io.ReadFull(conn, b); err != nil {
			return err
		}
		host = net.IP(b).String()
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return err
		}
		b := make([]byte, int(lb[0]))
		if _, err := io.ReadFull(conn, b); err != nil {
			return err
		}
		host = string(b)
	case 0x04:
		b := make([]byte, 16)
		if _, err := io.ReadFull(conn, b); err != nil {
			return err
		}
		host = net.IP(b).String()
	default:
		_, _ = conn.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return errors.New("不支援的 SOCKS 位址類型")
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBuf); err != nil {
		return err
	}
	port := binary.BigEndian.Uint16(portBuf)
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))

	dialCtx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	upstream, err := s.dial(dialCtx, "tcp", target)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return fmt.Errorf("本機 SOCKS 撥號 %s 失敗: %w", target, err)
	}
	defer func() { _ = upstream.Close() }()
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})

	done := make(chan struct{}, 2)
	go relay(conn, upstream, done)
	go relay(upstream, conn, done)
	<-done
	// 任一向結束就關閉兩端，喚醒另一個 relay；不呼叫 netstack 的 CloseWrite。
	_ = conn.Close()
	_ = upstream.Close()
	<-done
	return nil
}

func relay(dst, src net.Conn, done chan<- struct{}) {
	_, _ = io.Copy(dst, src)
	done <- struct{}{}
}
