package runner

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Dial establishes the authenticated local stream to one outbound. As with
// Mihomo's SOCKS inbound, a successful dial is not evidence of a response from
// the remote server. The caller should not record success until it receives data.
func (c *Core) Dial(ctx context.Context, id, address string) (net.Conn, error) {
	return c.open(ctx, id, address, false)
}

// Packet returns a connected datagram stream. The local framing preserves
// datagram boundaries and keeps the chosen node stable for the entire session.
func (c *Core) Packet(ctx context.Context, id, address string) (net.Conn, error) {
	return c.open(ctx, id, address, true)
}

var errFrame = errors.New("本机代理的数据格式错误")

func header(key [16]byte, address string, udp bool) ([]byte, error) {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || host == "" || len(host) > 255 || strings.ContainsAny(host, "\x00\r\n\t %") {
		return nil, errFrame
	}
	// VLESS v0: version, UUID, no addons, command, port, address.
	buf := make([]byte, 21, max(38, 23+len(host)))
	copy(buf[1:17], key[:])
	buf[18] = 1
	if udp {
		buf[18] = 2
	}
	binary.BigEndian.PutUint16(buf[19:21], uint16(n))
	if strings.Contains(host, ":") || host[0] >= '0' && host[0] <= '9' {
		if ip, e := netip.ParseAddr(host); e == nil {
			ip = ip.Unmap()
			typ := byte(1)
			if ip.Is6() {
				typ = 3
			}
			return append(append(buf, typ), ip.AsSlice()...), nil
		}
		if strings.Contains(host, ":") {
			return nil, errFrame
		}
	}
	return append(append(buf, 2, byte(len(host))), host...), nil
}

func (c *Core) open(ctx context.Context, id, address string, udp bool) (net.Conn, error) {
	if !c.Alive() {
		return nil, errNode
	}
	key, ok := c.users[id]
	if !ok {
		return nil, errNode
	}
	payload, err := header(key, address, udp)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s, err := new(net.Dialer).DialContext(ctx, "tcp4", c.ingress)
	if err != nil {
		return nil, errNode
	}
	stop := context.AfterFunc(ctx, func() { s.Close() })
	_, err = s.Write(payload)
	if !stop() || err != nil || ctx.Err() != nil || !c.Alive() {
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errNode
	}
	return &bridgeConn{Conn: s, udp: udp}, nil
}

type bridgeConn struct {
	net.Conn
	udp                     bool
	rmu, wmu                sync.Mutex
	ready                   bool
	readErr, writeErr       error
	readPrefix, writePrefix [2]byte
}

func (s *bridgeConn) CloseWrite() error {
	if cw, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (s *bridgeConn) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.readErr != nil {
		return 0, s.readErr
	}
	if len(p) == 0 {
		return 0, nil
	}
	if !s.ready {
		n, err := io.ReadFull(s.Conn, s.readPrefix[:])
		if err != nil {
			if n != 0 {
				s.readErr = err
			}
			return 0, err
		}
		if s.readPrefix != [2]byte{} {
			s.readErr = errFrame
			return 0, errFrame
		}
		s.ready = true
	}
	if !s.udp {
		return s.Conn.Read(p)
	}
	n, err := io.ReadFull(s.Conn, s.readPrefix[:])
	if err != nil {
		if n != 0 {
			s.readErr = err
		}
		return 0, err
	}
	size := int(binary.BigEndian.Uint16(s.readPrefix[:]))
	n, err = io.ReadFull(s.Conn, p[:min(size, len(p))])
	if err == nil && size > n {
		_, err = io.CopyN(io.Discard, s.Conn, int64(size-n))
	}
	if err != nil {
		s.readErr = err
		return 0, err
	}
	return n, nil
}

func (s *bridgeConn) Write(p []byte) (int, error) {
	if !s.udp {
		return s.Conn.Write(p)
	}
	if len(p) > 65535 {
		return 0, errFrame
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	binary.BigEndian.PutUint16(s.writePrefix[:], uint16(len(p)))
	vec := net.Buffers{s.writePrefix[:], p}
	_, err := vec.WriteTo(s.Conn)
	if err != nil {
		s.writeErr = err
		return 0, err
	}
	return len(p), nil
}
