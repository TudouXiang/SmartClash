package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func exitAttempt(s *Server, network, address string, from origin) (*attempt, error) {
	r := s.plan(s.ctx, network, address)
	r.from = from
	c := r.next()
	if c == nil {
		return r, errors.New("no route")
	}
	r.success()
	c.Close()
	return r, nil
}

func TestExitRouteSkipsLocalNodes(t *testing.T) {
	for _, network := range []string{"tcp", "udp"} {
		var proxyCalls atomic.Int32
		var directAddr string
		events := make(chan Event, 2)
		s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true },
			Report:     func(e Event) { events <- e },
			Candidates: func(_, _ string) []string { proxyCalls.Add(1); return []string{"node"} },
			Dial: func(context.Context, string, string, string) (net.Conn, error) {
				proxyCalls.Add(1)
				return nil, errors.New("must not use local node")
			}})
		s.lookup = func(context.Context, string, string) ([]net.IP, error) {
			return []net.IP{net.IPv4(203, 0, 113, 7)}, nil
		}
		s.direct = func(_ context.Context, gotNetwork, addr string) (net.Conn, error) {
			if gotNetwork != network {
				t.Errorf("wrong network %s", gotNetwork)
			}
			directAddr = addr
			return pipe(func(net.Conn) {}), nil
		}
		r, err := exitAttempt(s, network, "site.example:443", origin{})
		if err != nil || directAddr != "203.0.113.7:443" || proxyCalls.Load() != 0 || !r.systemExit {
			t.Fatalf("%s: err=%v direct=%q proxy=%d %+v", network, err, directAddr, proxyCalls.Load(), r)
		}
		e := <-events
		if !e.OK || e.Node != "" || !strings.Contains(e.Reason, "Tailscale 出口") {
			t.Fatalf("wrong event %+v", e)
		}
	}
}

func TestExitRouteNeverFallsBackToNode(t *testing.T) {
	var proxyCalls atomic.Int32
	events := make(chan Event, 2)
	s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true },
		Report:     func(e Event) { events <- e },
		Candidates: func(_, _ string) []string { proxyCalls.Add(1); return []string{"node"} },
		Dial: func(context.Context, string, string, string) (net.Conn, error) {
			proxyCalls.Add(1)
			return pipe(func(net.Conn) {}), nil
		}})
	s.direct = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("exit down") }
	if _, err := exitAttempt(s, "tcp", "site.example:443", origin{}); err == nil {
		t.Fatal("expected failure")
	}
	if proxyCalls.Load() != 0 {
		t.Fatal("fell back to local proxy node")
	}
	if s.Cached("tcp", "site.example:443") {
		t.Fatal("cached failed system exit route")
	}
	e := <-events
	if e.OK || !strings.Contains(e.Reason, "未回退本机节点") {
		t.Fatalf("unclear failure %+v", e)
	}
}

func TestExitRouteFakeIPDoesNotLoop(t *testing.T) {
	var directCalls atomic.Int32
	s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true }})
	s.lookup = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(198, 19, 10, 1)}, nil
	}
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		directCalls.Add(1)
		return nil, errors.New("no")
	}
	if _, err := exitAttempt(s, "tcp", "site.example:443", origin{}); err == nil {
		t.Fatal("fake-IP target unexpectedly connected")
	}
	if directCalls.Load() != 0 {
		t.Fatal("dialed local fake-IP resolver")
	}
}

func TestExitRoutePreservesExistingPolicies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cfg    Config
		addr   string
		from   origin
		want   string
		expect bool
	}{
		{"proxy-mode", Config{Mode: "proxy", FollowExit: true, ExitActive: func() bool { return true }}, "site.example:443", origin{}, "proxy", false},
		{"tailnet-forward", Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true }}, "site.example:443", origin{tailnet: true, device: "Phone"}, "proxy", false},
		{"protected", Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true }}, "printer.lan:443", origin{}, "direct", false},
		{"inactive", Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return false }}, "site.example:443", origin{}, "proxy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var direct, proxy atomic.Int32
			s := stub(tc.cfg)
			s.direct = func(context.Context, string, string) (net.Conn, error) {
				direct.Add(1)
				if tc.name == "protected" {
					return pipe(func(net.Conn) {}), nil
				}
				return nil, errors.New("direct down")
			}
			s.config.Store(&Config{Mode: tc.cfg.Mode, FollowExit: tc.cfg.FollowExit, ExitActive: tc.cfg.ExitActive, Timeout: 1500 * time.Millisecond,
				Candidates: func(_, _ string) []string { return []string{"node"} },
				Dial: func(context.Context, string, string, string) (net.Conn, error) {
					proxy.Add(1)
					return pipe(func(net.Conn) {}), nil
				}})
			r, err := exitAttempt(s, "tcp", tc.addr, tc.from)
			if err != nil || r.systemExit != tc.expect {
				t.Fatalf("unexpected route %+v %v", r, err)
			}
			if tc.want == "proxy" && proxy.Load() == 0 {
				t.Fatal("existing proxy path lost")
			}
			if tc.want == "direct" && direct.Load() == 0 {
				t.Fatal("protected direct path lost")
			}
		})
	}
}

func TestExitRouteRejectsDNSRebinding(t *testing.T) {
	s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true }})
	s.lookup = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.IPv4(10, 0, 0, 7)}, nil
	}
	var direct atomic.Int32
	s.direct = func(context.Context, string, string) (net.Conn, error) { direct.Add(1); return nil, errors.New("no") }
	r := s.plan(s.ctx, "tcp", "site.example:443")
	r.from = origin{}
	if !r.directOnly || !r.local {
		t.Fatalf("private DNS result was not isolated: %+v", r)
	}
	if direct.Load() != 0 {
		t.Fatal("private DNS result was dialed")
	}
	if !protectedIP(netip.MustParseAddr("10.0.0.7")) {
		t.Fatal("test precondition")
	}
}

func TestExitRouteCacheInvalidation(t *testing.T) {
	active := atomic.Bool{}
	active.Store(true)
	s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: active.Load})
	direct := atomic.Bool{}
	direct.Store(true)
	s.direct = func(context.Context, string, string) (net.Conn, error) {
		if direct.Load() {
			return pipe(func(net.Conn) {}), nil
		}
		return nil, errors.New("direct down")
	}
	r, err := exitAttempt(s, "tcp", "site.example:443", origin{})
	if err != nil || !r.systemExit {
		t.Fatalf("active route failed: %+v %v", r, err)
	}
	active.Store(false)
	direct.Store(false)
	s.Clear()
	var proxy atomic.Int32
	cfg := *s.config.Load()
	cfg.Candidates = func(_, _ string) []string { return []string{"node"} }
	cfg.Dial = func(context.Context, string, string, string) (net.Conn, error) {
		proxy.Add(1)
		return nil, errors.New("down")
	}
	s.Update(cfg)
	r, _ = exitAttempt(s, "tcp", "site.example:443", origin{})
	if r.systemExit || proxy.Load() == 0 {
		t.Fatalf("inactive state did not restore normal route: %+v calls=%d", r, proxy.Load())
	}
}

func TestExitRouteUDPDirectDial(t *testing.T) {
	var proxy atomic.Int32
	s := stub(Config{Mode: "auto", FollowExit: true, ExitActive: func() bool { return true },
		Candidates: func(_, _ string) []string { proxy.Add(1); return []string{"node"} },
		Dial: func(context.Context, string, string, string) (net.Conn, error) {
			proxy.Add(1)
			return nil, errors.New("proxy forbidden")
		}})
	var direct atomic.Int32
	s.direct = func(_ context.Context, network, addr string) (net.Conn, error) {
		direct.Add(1)
		if network != "udp" || addr != "203.0.113.7:443" {
			t.Errorf("wrong exit dial %s %s", network, addr)
		}
		return pipe(func(c net.Conn) { b := make([]byte, 4); io.ReadFull(c, b); c.Write(b) }), nil
	}
	r := s.plan(s.ctx, "udp", "site.example:443")
	r.from = origin{}
	c := r.next()
	if c == nil || !r.systemExit || direct.Load() != 1 || proxy.Load() != 0 {
		t.Fatalf("UDP exit failed direct=%d proxy=%d", direct.Load(), proxy.Load())
	}
	c.Close()
}
