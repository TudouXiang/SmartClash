package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func helloRecord(extension uint16) []byte {
	b := make([]byte, 56)
	copy(b, []byte{22, 3, 1, 0, 51, 1, 0, 0, 47, 3, 3})
	copy(b[43:], []byte{0, 0, 2, 0x13, 1, 1, 0, 0, 4})
	binary.BigEndian.PutUint16(b[52:], extension)
	return b
}

func TestOnlyEarlyTLS(t *testing.T) {
	h := helloRecord(123)
	if !replayable(h) {
		t.Fatal("valid hello not recognized")
	}
	for i := 0; i < len(h); i++ {
		if replayable(h[:i]) {
			t.Fatal("partial hello")
		}
	}
	for _, ext := range []uint16{41, 42, 0xfe0d} {
		if replayable(helloRecord(ext)) {
			t.Fatal("resumption or opaque hello")
		}
	}
	var replayed atomic.Int32
	cfg := Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"ok"} }, Dial: func(_ context.Context, _, _, _ string) (net.Conn, error) {
		replayed.Add(1)
		return pipe(func(c net.Conn) {
			first := make([]byte, len(h))
			if _, err := io.ReadFull(c, first); err != nil || !bytes.Equal(first, h) {
				t.Errorf("not just ClientHello")
				return
			}
			c.Write([]byte{22, 3, 3, 0, 2, 2, 0})
			app := make([]byte, 7)
			if _, err := io.ReadFull(c, app); err != nil || string(app) != "payload" {
				t.Error("missing payload")
			}
		}), nil
	}}
	s := stub(cfg)
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		return pipe(func(c net.Conn) {
			first := make([]byte, len(h))
			io.ReadFull(c, first)
			if !bytes.Equal(first, h) {
				t.Error("not a hello")
			}
			c.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
			if n, _ := c.Read(first); n != 0 {
				t.Error("application data sent before retry")
			}
		}), nil
	}
	got := runTunnel(t, s, append(h, []byte("payload")...))
	if len(got) != 7 || got[0] != 22 || replayed.Load() != 1 || !s.Cached("tcp", "site.example:443") {
		t.Fatal("early TLS fallback not confirmed")
	}
	s.Clear()
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		return pipe(func(c net.Conn) { message := make([]byte, 63); io.ReadFull(c, message) }), nil
	}
	runTunnel(t, s, append(helloRecord(42), []byte("payload")...))
	if replayed.Load() != 1 {
		t.Fatal("replayed early data")
	}
}
func TestNoBusinessReplay(t *testing.T) {
	var count atomic.Int32
	cfg := Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"first", "second"} }, Dial: func(_ context.Context, _, _, _ string) (net.Conn, error) {
		count.Add(1)
		return pipe(func(c net.Conn) { b := make([]byte, 1000); c.Read(b) }), nil
	}}
	s := stub(cfg)
	runTunnel(t, s, []byte("critical payload"))
	if count.Load() != 1 || s.Cached("tcp", "site.example:443") {
		t.Fatal("replayed tunnel or remembered failure")
	}
	a, b := net.Pipe()
	defer b.Close()
	done := make(chan struct{})
	go func() { defer close(done); defer a.Close(); s.handle(a) }()
	b.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprint(b, "POST http://site.example/send HTTP/1.1\r\nHost: site.example\r\nContent-Length: 4\r\n\r\nonce")
	got, _ := io.ReadAll(b)
	<-done
	if count.Load() != 2 || !bytes.Contains(got, []byte("502")) || s.Cached("tcp", "site.example:80") {
		t.Fatalf("replayed POST or remembered failure %v", count.Load())
	}
}

func TestCacheMissAndRecovery(t *testing.T) {
	cfg := Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"proxy"} }, Dial: func(_ context.Context, _, _, _ string) (net.Conn, error) { return nil, errors.New("down") }}
	s := stub(cfg)
	if s.plan(s.ctx, "tcp", "site.example:80").next() != nil || s.Cached("tcp", "site.example:80") {
		t.Fatal("all routes failed")
	}
	s.remember(s.config.Load(), "tcp\x00site.example:80", time.Minute, false)
	s.direct = func(context.Context, string, string) (net.Conn, error) { return pipe(func(c net.Conn) {}), nil }
	c := s.plan(s.ctx, "tcp", "site.example:80").next()
	if c == nil || s.Cached("tcp", "site.example:80") {
		t.Fatal("could not recover direct")
	}
	c.Close()
	s.remember(s.config.Load(), "tcp\x00site.example:80", time.Nanosecond, false)
	time.Sleep(time.Millisecond)
	if s.Cached("tcp", "site.example:80") {
		t.Fatal("expired failure record retained")
	}
}

func TestSyntheticDNSRoutes(t *testing.T) {
	const site = "site.example:443"
	fake := net.IPv4(198, 19, 10, 1)
	private := net.IPv4(192, 168, 0, 4)
	public := net.IPv4(203, 0, 113, 7)
	for _, tc := range []struct {
		mode, target string
		ips          []net.IP
		direct       string // empty when the original name must go to the proxy
	}{
		{"auto", site, []net.IP{fake}, ""},
		{"proxy", site, []net.IP{fake}, ""},
		{"auto", site, []net.IP{fake, public}, "203.0.113.7:443"},
		{"proxy", site, []net.IP{fake, private}, "192.168.0.4:443"},
		{"proxy", site, []net.IP{private, fake}, "192.168.0.4:443"},
		{"proxy", "box.ts.net:443", []net.IP{fake}, "198.19.10.1:443"},
		{"proxy", "site.example:22", []net.IP{fake}, "198.19.10.1:22"},
		{"direct", site, []net.IP{fake}, "198.19.10.1:443"},
		{"proxy", "198.18.10.1:443", nil, "198.18.10.1:443"},
	} {
		for _, network := range []string{"tcp", "udp"} {
			var direct, proxy string
			s := stub(Config{
				Mode:       tc.mode,
				Candidates: func(_, _ string) []string { return []string{"one"} },
				Dial: func(_ context.Context, _, _, addr string) (net.Conn, error) {
					proxy = addr
					return pipe(func(net.Conn) {}), nil
				},
			})
			s.lookup = func(context.Context, string, string) ([]net.IP, error) { return tc.ips, nil }
			s.direct = func(_ context.Context, _, addr string) (net.Conn, error) {
				direct = addr
				return pipe(func(net.Conn) {}), nil
			}
			c := s.plan(s.ctx, network, tc.target).next()
			if c == nil {
				t.Fatalf("missing route for %s %+v", network, tc)
			}
			c.Close()
			wantProxy := ""
			if tc.direct == "" {
				wantProxy = tc.target
			}
			if direct != tc.direct || proxy != wantProxy {
				t.Errorf("%s %+v: direct=%q proxy=%q", network, tc, direct, proxy)
			}
		}
	}
}

func TestUDPTrial(t *testing.T) {
	s := stub(Config{Mode: "auto"})
	if !recognizable("53", []byte{1, 3, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 3, 'w', 'w', 'w', 0, 0, 1, 0, 1}) {
		t.Fatal("DNS question")
	}
	q := make([]byte, 1200)
	copy(q, []byte{0xc0, 0, 0, 0, 1, 8})
	if !recognizable("443", q) {
		t.Fatal("QUIC initial")
	}
	q[0] = 0xe0
	if recognizable("443", q) || recognizable("53", []byte("oneway")) || recognizable("5500", q) {
		t.Fatal("generic datagrams must not trigger fallback")
	}
	r := s.plan(s.ctx, "udp", "site.example:443")
	r.timeStarted = time.Now()
	r.missedDatagram()
	if s.Cached("udp", r.address) {
		t.Fatal("probe miss treated as proxy success")
	}
	next := s.plan(s.ctx, "udp", r.address)
	if !next.trial {
		t.Fatal("no limited trial for next session")
	}
	next.node = "ok"
	next.success()
	if !s.Cached("udp", r.address) || s.Cached("tcp", r.address) {
		t.Fatal("confirmed UDP cache missing")
	}
}

func BenchmarkGateway(b *testing.B) {
	b.Run("remembered", func(b *testing.B) {
		s := stub(Config{Mode: "auto"})
		s.remember(s.config.Load(), "tcp\x00site.example:80", time.Minute, false)
		for b.Loop() {
			if !s.Cached("tcp", "site.example:80") {
				b.Fatal("miss")
			}
		}
	})
	b.Run("publicIP", func(b *testing.B) {
		s := stub(Config{Mode: "auto"})
		for b.Loop() {
			_ = s.plan(s.ctx, "tcp", "203.0.113.7:443")
		}
	})
	b.Run("tls-check", func(b *testing.B) {
		h := helloRecord(123)
		for b.Loop() {
			if !replayable(h) {
				b.Fatal("rejected")
			}
		}
	})
	b.Run("new-route", func(b *testing.B) {
		s := stub(Config{Mode: "auto"})
		keys := make([]string, 8192)
		for i := range keys {
			keys[i] = fmt.Sprint(i)
		}
		i := 0
		for b.Loop() {
			s.remember(s.config.Load(), keys[i%len(keys)], 5*time.Minute, false)
			i++
		}
	})
}

func TestTunnelTLSAlertIsNotSuccessOrRetry(t *testing.T) {
	h := helloRecord(123)
	var calls atomic.Int32
	alert := []byte{21, 3, 3, 0, 2, 2, 40}
	s := stub(Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"first", "second"} }, Dial: func(_ context.Context, _, _, _ string) (net.Conn, error) {
		calls.Add(1)
		return pipe(func(c net.Conn) { io.ReadFull(c, make([]byte, len(h))); c.Write(alert) }), nil
	}})
	if got := runTunnel(t, s, h); !bytes.Equal(got, alert) || calls.Load() != 1 || s.Cached("tcp", "site.example:443") {
		t.Fatal("replayed or cached a TLS alert")
	}
}
func TestBoundedFailureMemory(t *testing.T) {
	s := stub(Config{Mode: "auto"})
	old := s.config.Load()
	s.remember(old, "old", time.Minute, false)
	for i := 0; i < 8200; i++ {
		s.remember(old, fmt.Sprint(i), time.Minute, false)
	}
	if len(s.routes) != 4096 || s.route("old").until != 0 || s.route("8199").until == 0 {
		t.Fatal("cache eviction failed")
	}
	s.Clear()
	s.remember(old, "stale", time.Minute, false)
	if len(s.routes) != 0 {
		t.Fatal("clear raced with a stale report")
	}
}
func TestUDPNextSessionOnly(t *testing.T) {
	// Simulate a DNS request whose direct target reports no response. The
	// second session via a node must be scheduled by the client, not a replay.
	var direct, proxy atomic.Int32
	target := "site.example:53"
	packet := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 'x', 0, 0, 1, 0, 1}
	s := stub(Config{Mode: "auto", Candidates: func(_, _ string) []string { return []string{"one"} }, Dial: func(_ context.Context, network, id, address string) (net.Conn, error) {
		if network != "udp" || address != target {
			t.Error("lost original domain")
		}
		proxy.Add(1)
		return pipe(func(c net.Conn) { buf := make([]byte, len(packet)); io.ReadFull(c, buf); buf[2] = 0x81; c.Write(buf) }), nil
	}})
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		direct.Add(1)
		return pipe(func(c net.Conn) { io.ReadFull(c, make([]byte, len(packet))) }), nil
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	a := association{socket: sock, s: s, ctx: s.ctx}
	q := make(chan []byte, 1)
	q <- packet
	addr := sock.LocalAddr().(*net.UDPAddr).AddrPort()
	a.flow(target, addr, nil, q)
	if proxy.Load() != 0 || direct.Load() != 1 || s.Cached("udp", target) {
		t.Fatal("first datagram replayed or cached")
	}
	q <- packet
	a.flow(target, addr, nil, q)
	if proxy.Load() != 1 || direct.Load() != 1 || !s.Cached("udp", target) {
		t.Fatal("missing subsequent trial")
	}
}
