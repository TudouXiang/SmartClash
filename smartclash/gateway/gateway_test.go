package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func localProxy(t *testing.T, cfg Config) *Server {
	t.Helper()
	s, err := Start(0, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
func clientConn(t *testing.T, s *Server) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(s.Port()), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(4 * time.Second))
	return c
}
func read(t *testing.T, r io.Reader, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		t.Fatal(err)
	}
	return b
}
func socksConn(t *testing.T, s *Server) net.Conn {
	t.Helper()
	c := clientConn(t, s)
	c.Write([]byte{5, 1, 0})
	if !bytes.Equal(read(t, c, 2), []byte{5, 0}) {
		t.Fatal("greeting failed")
	}
	return c
}
func TestMixed(t *testing.T) {
	var proxies atomic.Int32
	s := localProxy(t, Config{Mode: "proxy", Candidates: func(_, _ string) []string { proxies.Add(1); return nil }, Dial: func(context.Context, string, string, string) (net.Conn, error) { return nil, errors.New("not allowed") }})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Hop") != "" {
			t.Error("hop headers leaked")
		}
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "ok %s%s", r.URL.Path, body)
	}))
	defer origin.Close()
	target := strings.TrimPrefix(origin.URL, "http://")
	p, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(s.Port()))
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(p)}, Timeout: 3 * time.Second}
	req, _ := http.NewRequest("POST", origin.URL+"/upload", strings.NewReader(" payload"))
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "unused")
	req.Header.Set("Proxy-Authorization", "Basic test")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "ok /upload payload" {
		t.Fatalf("wrong POST %q", got)
	}
	c := clientConn(t, s)
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nGET /tunnel HTTP/1.0\r\n\r\n", target, target)
	text, err := io.ReadAll(c)
	if err != nil || !strings.Contains(string(text), "ok /tunnel") || !strings.Contains(string(text), "200 Connection Established") {
		t.Fatalf("tunnel %v %q", err, text)
	}
	c = socksConn(t, s)
	_, port, _ := net.SplitHostPort(target)
	n, _ := strconv.Atoi(port)
	c.Write(append([]byte{5, 1, 0, 1, 127, 0, 0, 1, byte(n >> 8), byte(n)}, []byte("GET /socks HTTP/1.0\r\n\r\n")...))
	if read(t, c, 10)[1] != 0 {
		t.Fatal("socks denied")
	}
	text, err = io.ReadAll(c)
	if err != nil || !strings.Contains(string(text), "ok /socks") {
		t.Fatalf("socks %v %q", err, text)
	}
	if proxies.Load() != 0 {
		t.Fatal("local route left host")
	}
	c = clientConn(t, s)
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: unreachable.invalid\r\n\r\n")
	if !bytes.Contains(read(t, c, 12), []byte("400")) {
		t.Fatal("expected absolute proxy URL")
	}
	c = socksConn(t, s)
	c.Write([]byte{5, 1, 0, 1, 127, 0, 0, 1, byte(s.Port() >> 8), byte(s.Port())})
	if read(t, c, 10)[1] == 0 {
		t.Fatal("recursive listener allowed")
	}
}
func TestUDPAssociate(t *testing.T) {
	s := localProxy(t, Config{Mode: "direct"})
	c := socksConn(t, s)
	c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	reply := read(t, c, 10)
	if reply[1] != 0 {
		t.Fatal("udp denied")
	}
	target := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(reply[8:]))}
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	origin, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	for range 3 {
		origin.SetDeadline(time.Now().Add(3 * time.Second))
		socket.SetDeadline(time.Now().Add(3 * time.Second))
		p := origin.LocalAddr().(*net.UDPAddr).Port
		frame := append([]byte{0, 0, 1, 1, 127, 0, 0, 1, byte(p >> 8), byte(p)}, []byte("test udp")...)
		socket.WriteToUDP(frame, target) // illegal fragments must be discarded
		frame[2] = 0
		frame[10] = 'T'
		socket.WriteToUDP(frame, target)
		b := make([]byte, 1024)
		n, source, err := origin.ReadFromUDP(b)
		if err != nil || string(b[:n]) != "Test udp" {
			t.Fatalf("udp relay %v %q", err, b[:n])
		}
		origin.WriteToUDP(b[:n], source)
		n, _, err = socket.ReadFromUDP(b)
		if err != nil || !bytes.Equal(frame, b[:n]) {
			t.Fatalf("udp return frame %v %q", err, b[:n])
		}
	}
}
func TestCloseAndValidation(t *testing.T) {
	if _, err := Start(-1, Config{}); err == nil {
		t.Fatal("negative port")
	}
	for _, h := range []string{"", "../x", "*.host", "a..b", "bad host", ":x", "bad\nip"} {
		if _, err := endpoint(h, "443"); err == nil {
			t.Errorf("invalid endpoint %q", h)
		}
	}
	s := localProxy(t, Config{Mode: "direct"})
	c := socksConn(t, s)
	c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	read(t, c, 10)
	slow := clientConn(t, s)
	slow.Write([]byte("CON"))
	s.Close()
	if _, err := slow.Read(make([]byte, 1)); err == nil {
		t.Fatal("didn't cancel client")
	}
}
func stub(cfg Config) *Server {
	s := &Server{ctx: context.Background(), routes: make(map[string]entry)}
	s.direct = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no direct") }
	s.lookup = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(203, 0, 113, 7)}, nil
	}
	s.Update(cfg)
	return s
}
func TestProtectedTargets(t *testing.T) {
	s := stub(Config{Mode: "proxy"})
	for _, address := range []string{"localhost:88", "printer:7125", "host.ts.net:443", "node.lan:122", "127.0.0.1:8080", "100.64.0.1:9780", "[fd7a:115c:a1e0::1]:2", "10.1.0.2:123", "[fe80::9]:443", "[::ffff:192.168.1.1]:80", "203.0.113.7:22", "169.254.169.254:80"} {
		if !Protected(address) || !s.plan(s.ctx, "tcp", address).directOnly {
			t.Errorf("not isolated %s", address)
		}
	}
	if Protected("external.example:443") || s.plan(s.ctx, "tcp", "external.example:443").directOnly {
		t.Fatal("all public names excluded")
	}
	s.lookup = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(203, 0, 113, 1), net.IPv4(10, 0, 0, 3)}, nil
	}
	if !s.plan(s.ctx, "tcp", "split.example:443").directOnly {
		t.Fatal("split horizon resolved to private IP")
	}
	if got, err := endpoint("Upper.EXAMPLE.", "00022"); err != nil || got != "upper.example:22" {
		t.Fatal("canonical endpoint")
	}
}

// Single-socket in-memory round trip. Stub lookups and dials cannot touch a
// real public interface, even when the test uses a remote-looking domain.
func runTunnel(t *testing.T, s *Server, payload []byte) []byte {
	t.Helper()
	a, b := net.Pipe()
	defer b.Close()
	done := make(chan struct{})
	go func() { defer close(done); defer a.Close(); s.handle(a) }()
	b.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprint(b, "CONNECT site.example:443 HTTP/1.1\r\nHost: site.example:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(b), &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT failed: %v", err)
	}
	b.Write(payload)
	output, err := io.ReadAll(b)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	return output
}
func pipe(h func(net.Conn)) net.Conn {
	a, b := net.Pipe()
	go func() { defer b.Close(); b.SetDeadline(time.Now().Add(2 * time.Second)); h(b) }()
	return a
}
func TestRetriesAndCache(t *testing.T) {
	var calls, first, second atomic.Int32
	cfg := Config{Mode: "auto", TTL: time.Minute, Candidates: func(_, addr string) []string {
		if addr != "site.example:443" {
			t.Errorf("lost original domain %s", addr)
		}
		return []string{"a", "b"}
	}, Dial: func(_ context.Context, _, id, _ string) (net.Conn, error) {
		if id == "a" {
			first.Add(1)
			return nil, errors.New("failed")
		}
		second.Add(1)
		return pipe(func(c net.Conn) {
			b := make([]byte, 4)
			io.ReadFull(c, b)
			c.Write(b)
		}), nil
	}}
	s := stub(cfg)
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("failed")
	}
	for range 2 {
		if string(runTunnel(t, s, []byte("ping"))) != "ping" {
			t.Fatal("no echo")
		}
	}
	if !s.Cached("tcp", "site.example:443") || s.Cached("udp", "site.example:443") || s.Cached("tcp", "site.example:80") {
		t.Fatal("incorrect cache key")
	}
	if calls.Load() != 1 || first.Load() != 2 || second.Load() != 2 {
		t.Fatal("cache or candidates failed")
	}
	s.Clear()
	if s.Cached("tcp", "site.example:443") {
		t.Fatal("cache not cleared")
	}
	cfg.Mode = "proxy"
	s.Update(cfg)
	runTunnel(t, s, []byte("ping"))
	if calls.Load() != 1 || s.Cached("tcp", "site.example:443") {
		t.Fatal("proxy mode misremembered direct route")
	}
}

// An actual TLS client and HTTPS server. The first fake route disappears
// during its ClientHello. The authenticated retry must carry the POST once.
func TestRealHTTPSFallback(t *testing.T) {
	var posts, hellos atomic.Int32
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "one" || r.Method != "POST" {
			t.Error("bad upload")
		}
		posts.Add(1)
		io.WriteString(w, "received")
	}))
	defer site.Close()
	s := stub(Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"route"} }, Dial: func(ctx context.Context, network, id, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", site.Listener.Addr().String())
	}})
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		return pipe(func(c net.Conn) {
			if replayable(takeRecord(bufio.NewReader(c))) {
				hellos.Add(1)
			}
		}), nil
	}
	a, b := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	defer b.Close()
	s.ctx = ctx
	done := make(chan struct{})
	go func() { defer close(done); defer a.Close(); s.handle(a) }()
	b.SetDeadline(time.Now().Add(4 * time.Second))
	fmt.Fprint(b, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	response, err := http.ReadResponse(bufio.NewReader(b), &http.Request{Method: "CONNECT"})
	if err != nil || response.StatusCode != 200 {
		t.Fatal("CONNECT failed")
	}
	roots := x509.NewCertPool()
	roots.AddCert(site.Certificate())
	tlsClient := tls.Client(b, &tls.Config{ServerName: "example.com", RootCAs: roots})
	if err = tlsClient.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(tlsClient, "POST / HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\nContent-Length: 3\r\n\r\none")
	got, err := io.ReadAll(tlsClient)
	if err != nil || !bytes.Contains(got, []byte("received")) {
		t.Fatalf("no reply %v", err)
	}
	b.Close()
	<-done
	if posts.Load() != 1 || hellos.Load() != 1 || !s.Cached("tcp", "example.com:443") {
		t.Fatal("unexpected attempts")
	}
}
