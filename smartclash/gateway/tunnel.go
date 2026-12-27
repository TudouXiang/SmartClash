package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"time"
)

// An opaque tunnel has no application-level retry contract. The one narrow
// exception is a complete, unanswered TLS ClientHello before any other
// upstream bytes. Buffered application bytes stay local until the choice
// is final. No TLS termination, certificate handling or payload logging.
func (s *Server) tunnel(client net.Conn, input *bufio.Reader, address string, socks bool, from origin) {
	r := s.plan(s.ctx, "tcp", address)
	r.from = from
	upstream := r.next()
	if upstream == nil {
		if socks {
			socksReply(client, 4, 0)
		} else {
			problem(client, "502 Bad Gateway")
		}
		return
	}
	confirmed := false
	_ = client.SetDeadline(time.Time{})
	var err error
	if socks {
		err = socksReply(client, 0, 0)
	} else {
		_, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	}
	if err != nil {
		upstream.Close()
		return
	}
	_, port, _ := net.SplitHostPort(address)
	if !r.directOnly && (port == "443" || port == "8443" || port == "9443") {
		_ = client.SetReadDeadline(time.Now().Add(8 * time.Second))
		hello := takeRecord(input)
		_ = client.SetReadDeadline(time.Time{})
		if replayable(hello) {
			upstream = r.handshake(client, upstream, hello)
			if upstream == nil {
				return
			}
			confirmed = true
		} else if len(hello) > 0 {
			_ = upstream.SetWriteDeadline(time.Now().Add(8 * time.Second))
			_, err = upstream.Write(hello)
			_ = upstream.SetWriteDeadline(time.Time{})
			if err != nil {
				upstream.Close()
				return
			}
		}
	}
	if confirmed && !r.skipSuccess {
		r.success()
	}
	relay(s.ctx, client, input, upstream, r, confirmed)
}

func (r *attempt) handshake(client, upstream net.Conn, hello []byte) net.Conn {
	for upstream != nil {
		timeout := r.cfg.Timeout
		if r.node != "" {
			timeout = min(time.Until(r.deadline), max(timeout, 3*time.Second))
		}
		_ = upstream.SetDeadline(time.Now().Add(timeout))
		var first [6]byte
		stop := context.AfterFunc(r.parent, func() { upstream.Close() })
		_, err := upstream.Write(hello)
		if err == nil {
			n, readErr := io.ReadFull(upstream, first[:])
			if n > 0 && (readErr != nil || first[0] != 22 || first[1] != 3 || first[5] != 2) {
				// An alert or non-TLS response is terminal, not a reason to
				// replay the handshake. Pass it through but do not cache it.
				stop()
				_ = upstream.SetDeadline(time.Time{})
				if _, err = client.Write(first[:n]); err != nil {
					upstream.Close()
					return nil
				}
				r.report(false, "未收到 TLS ServerHello")
				r.skipSuccess = true
				return upstream
			}
			err = readErr
		}
		if !stop() {
			return nil
		}
		if err == nil {
			_ = upstream.SetDeadline(time.Time{})
			if _, err = client.Write(first[:]); err != nil {
				upstream.Close()
				return nil
			}
			return upstream
		}
		upstream.Close()
		r.report(false, "TLS 握手未收到响应")
		if r.parent.Err() != nil {
			return nil
		}
		upstream = r.next()
	}
	return nil
}
func takeRecord(input *bufio.Reader) []byte {
	t, err := input.Peek(1)
	if err != nil || t[0] != 22 {
		return nil
	}
	h, err := input.Peek(5)
	if err != nil || h[1] != 3 || h[2] > 3 {
		return nil
	}
	size := int(binary.BigEndian.Uint16(h[3:]))
	if size < 42 || size > 16384 {
		return nil
	}
	b := make([]byte, 5+size)
	n, _ := io.ReadFull(input, b)
	return b[:n]
}

func replayable(record []byte) bool {
	if len(record) < 50 || record[0] != 22 || record[1] != 3 || record[2] > 3 || int(binary.BigEndian.Uint16(record[3:])) != len(record)-5 {
		return false
	}
	h := record[5:]
	if h[0] != 1 || h[1] != 0 || int(binary.BigEndian.Uint16(h[2:])) != len(h)-4 || h[4] != 3 {
		return false
	}
	// Handshake header, legacy version, random, session ID, cipher suites,
	// compression methods and an exactly bounded extensions block.
	b := h[38:]
	if len(b) < 1 || b[0] > 32 {
		return false
	}
	skip := int(b[0]) + 1
	if len(b) < skip+2 {
		return false
	}
	b = b[skip:]
	ciphers := int(binary.BigEndian.Uint16(b))
	if ciphers < 2 || ciphers%2 != 0 || len(b) < ciphers+3 {
		return false
	}
	b = b[2+ciphers:]
	skip = int(b[0]) + 1
	if skip <= 1 || len(b) < skip+2 {
		return false
	}
	b = b[skip:]
	if int(binary.BigEndian.Uint16(b)) != len(b)-2 {
		return false
	}
	for b = b[2:]; len(b) > 0; {
		if len(b) < 4 {
			return false
		}
		code, size := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		if size > len(b)-4 || code == 41 || code == 42 || code == 0xfe0d {
			return false
		} // PSK, early data, ECH
		b = b[4+size:]
	}
	return true
}

func relay(ctx context.Context, client net.Conn, buffered *bufio.Reader, upstream net.Conn, r *attempt, confirmed bool) {
	defer upstream.Close()
	stop := context.AfterFunc(ctx, func() { upstream.Close() })
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Drain pipelined bytes, then let io.Copy use the native TCP fast path.
		if n := buffered.Buffered(); n > 0 {
			if _, err := io.CopyN(upstream, buffered, int64(n)); err != nil {
				upstream.Close()
				return
			}
		}
		_, err := io.Copy(upstream, client)
		if w, ok := upstream.(interface{ CloseWrite() error }); ok && err == nil {
			_ = w.CloseWrite()
			_ = upstream.SetReadDeadline(time.Now().Add(time.Minute))
		} else {
			upstream.Close()
		}
	}()
	if !confirmed {
		// SOCKS acknowledgement from a local core proves only that the local
		// listener accepted the request, not that the destination is reachable.
		var b [1]byte
		if _, err := io.ReadFull(upstream, b[:]); err == nil {
			r.success()
			_, _ = client.Write(b[:])
			confirmed = true
		} else if r.node != "" {
			r.report(false, "上游未返回数据，未重放请求")
		}
	}
	if confirmed {
		_, _ = io.Copy(client, upstream)
	}
	client.Close()
	upstream.Close()
	<-done
}
