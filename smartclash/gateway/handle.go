package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handle(client net.Conn) {
	input := &io.LimitedReader{R: client, N: 64 << 10}
	r := bufio.NewReader(input)
	start, err := r.Peek(1)
	if err != nil {
		return
	}
	if start[0] == 5 {
		input.N = math.MaxInt64
		s.socks(client, r, nil)
		return
	}
	req, err := http.ReadRequest(r)
	if err != nil || req.URL.User != nil {
		problem(client, "400 Bad Request")
		return
	}
	input.N = math.MaxInt64
	if req.Method == http.MethodConnect {
		h, p, err := net.SplitHostPort(req.Host)
		addr, ae := endpoint(h, p)
		if err != nil || ae != nil || req.ContentLength != 0 || len(req.TransferEncoding) > 0 {
			problem(client, "400 Bad Request")
			return
		}
		s.tunnel(client, r, addr, false, origin{})
		return
	}
	if req.URL.Scheme != "http" || req.URL.Host == "" || req.Header.Get("Upgrade") != "" {
		problem(client, "400 Bad Request")
		return
	}
	p := req.URL.Port()
	if p == "" {
		p = "80"
	}
	addr, err := endpoint(req.URL.Hostname(), p)
	if err != nil {
		problem(client, "400 Bad Request")
		return
	}
	s.forward(client, req, addr)
}

func problem(w io.Writer, status string) {
	_, _ = io.WriteString(w, "HTTP/1.1 "+status+"\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
}

func stripHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for key := range strings.SplitSeq(v, ",") {
			h.Del(strings.TrimSpace(key))
		}
	}
	for _, key := range []string{"Connection", "Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(key)
	}
}

// Use one fresh upstream connection per absolute-form HTTP request. There
// is intentionally no retry after RoundTrip has started, even on a reset.
func (s *Server) forward(client net.Conn, req *http.Request, address string) {
	r := s.plan(s.ctx, "tcp", address)
	c := r.next()
	if c == nil {
		problem(client, "502 Bad Gateway")
		return
	}
	defer c.Close()
	_ = client.SetDeadline(time.Time{})
	if strings.EqualFold(req.Header.Get("Expect"), "100-continue") {
		_, _ = io.WriteString(client, "HTTP/1.1 100 Continue\r\n\r\n")
		req.Header.Del("Expect")
	}
	stripHop(req.Header)
	req.RequestURI = ""
	req.Close = true
	req = req.WithContext(s.ctx)
	tr := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			if c == nil {
				return nil, errAddress
			}
			picked := c
			c = nil
			return picked, nil
		},
		DisableKeepAlives: true, DisableCompression: true,
		ResponseHeaderTimeout: 90 * time.Second, MaxResponseHeaderBytes: 1 << 20,
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		r.report(false, "未收到 HTTP 响应，未重放请求")
		problem(client, "502 Bad Gateway")
		return
	}
	defer resp.Body.Close()
	r.success()
	resp.Close = true
	stripHop(resp.Header)
	_ = resp.Write(client)
}

// The origin belongs to one tunnel or UDP control connection, never to a
// destination, route entry, HTTP header, or the last active Tailscale peer.
type origin struct {
	tailnet bool
	device  string
}

// RFC 1929 is mandatory on the relay socket. No failure can fall back to
// the unauthenticated mixed listener. The opaque credentials stay here.
func authenticateExit(r io.Reader, auth exitAuth) (string, bool) {
	var b [2 + 32 + 1 + 64]byte
	if _, err := io.ReadFull(r, b[:2]); err != nil || b[0] != 1 || b[1] != 32 {
		return "", false
	}
	if _, err := io.ReadFull(r, b[2:35]); err != nil || b[34] != 64 {
		return "", false
	}
	if _, err := io.ReadFull(r, b[35:]); err != nil {
		return "", false
	}
	return auth(string(b[2:34]), string(b[35:]))
}

func (s *Server) socks(client net.Conn, r *bufio.Reader, auth exitAuth) {
	var from origin
	method := byte(0)
	if auth != nil {
		method = 2
	}
	var b [255]byte
	if _, err := io.ReadFull(r, b[:2]); err != nil || b[0] != 5 {
		return
	}
	methods := b[:int(b[1])]
	if _, err := io.ReadFull(r, methods); err != nil || bytes.IndexByte(methods, method) < 0 {
		_, _ = client.Write([]byte{5, 255})
		return
	}
	if _, err := client.Write([]byte{5, method}); err != nil {
		return
	}
	if auth != nil {
		device, ok := authenticateExit(r, auth)
		if !ok {
			_, _ = client.Write([]byte{1, 1})
			return
		}
		if _, err := client.Write([]byte{1, 0}); err != nil {
			return
		}
		from = origin{tailnet: true, device: device}
	}
	if _, err := io.ReadFull(r, b[:3]); err != nil || b[0] != 5 || b[2] != 0 {
		return
	}
	cmd := b[1]
	h, p, err := readTarget(r)
	if err != nil {
		socksReply(client, 8, 0)
		return
	}
	switch cmd {
	case 1:
		address, err := endpoint(h, strconv.Itoa(p))
		if err != nil {
			socksReply(client, 8, 0)
			return
		}
		s.tunnel(client, r, address, true, from)
	case 3:
		s.associate(client, r, p, from)
	default:
		socksReply(client, 7, 0)
	}
}

func socksReply(c io.Writer, code byte, port int) error {
	_, err := c.Write([]byte{5, code, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)})
	return err
}

func readTarget(r io.Reader) (string, int, error) {
	var b [257]byte
	if _, err := io.ReadFull(r, b[:1]); err != nil {
		return "", 0, err
	}
	length := 0
	domain := false
	switch b[0] {
	case 1:
		length = 4
	case 4:
		length = 16
	case 3:
		domain = true
		if _, err := io.ReadFull(r, b[:1]); err != nil || b[0] == 0 {
			return "", 0, errAddress
		}
		length = int(b[0])
	default:
		return "", 0, errAddress
	}
	if _, err := io.ReadFull(r, b[:length+2]); err != nil {
		return "", 0, err
	}
	port := int(binary.BigEndian.Uint16(b[length:]))
	if domain {
		return string(b[:length]), port, nil
	}
	addr, _ := netip.AddrFromSlice(b[:length])
	return addr.String(), port, nil
}
