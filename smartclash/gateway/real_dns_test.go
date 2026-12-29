package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNoDialNoFallbackMemory(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"fake", "虚拟地址"}, {"no dns", "没有可用"}, {"late", "预算"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var event Event
			s := stub(Config{Mode: "auto", Report: func(e Event) { event = e },
				Candidates: func(string, string) []string { return []string{"one"} },
				Dial:       func(context.Context, string, string, string) (net.Conn, error) { return pipe(func(net.Conn) {}), nil },
			})
			s.lookup = func(context.Context, string, string) ([]net.IP, error) {
				if tc.name == "no dns" {
					return nil, errors.New("DNS")
				}
				if tc.name == "fake" {
					return []net.IP{net.IPv4(198, 18, 1, 1)}, nil
				}
				return []net.IP{net.IPv4(8, 8, 8, 8)}, nil
			}
			r := s.plan(t.Context(), "tcp", "github.com:443")
			if tc.name == "late" {
				r.deadline = time.Now().Add(-time.Second)
			}
			c := r.next()
			if c == nil {
				t.Fatal("proxy unreachable")
			}
			c.Close()
			r.success()
			if r.dialed || !event.OK || !strings.Contains(event.Reason, tc.reason) || s.Cached("tcp", r.address) {
				t.Fatalf("unexpected diagnosis %+v", event)
			}
		})
	}
}

func TestRecoveryOnlyForEligibleSyntheticTargets(t *testing.T) {
	fake, public, private := net.IPv4(198, 18, 0, 6), net.IPv4(8, 8, 4, 4), net.IPv4(192, 168, 1, 2)
	for _, tc := range []struct {
		addr, mode              string
		ips                     []net.IP
		remote, disabled, probe bool
	}{
		{"github.com:443", "auto", []net.IP{fake}, false, false, true},
		{"github.com:443", "auto", []net.IP{fake}, true, false, false},
		{"github.com:443", "auto", []net.IP{fake}, false, true, false},
		{"github.com:443", "auto", []net.IP{fake, public}, false, false, false},
		{"github.com:443", "auto", []net.IP{fake, private}, false, false, false},
		{"github.com:443", "proxy", []net.IP{fake}, false, false, false},
		{"github.com:443", "direct", []net.IP{fake}, false, false, false},
		{"github.com:22", "auto", []net.IP{fake}, false, false, false},
		{"github.com:443", "auto", nil, false, false, false},
		{"intranet.github.com:443", "auto", []net.IP{fake}, false, false, false},
		{"private.ts.net:443", "auto", []net.IP{fake}, false, false, false},
		{"host.lan:443", "auto", []net.IP{fake}, false, false, false},
	} {
		s := stub(Config{Mode: tc.mode, RealDNS: !tc.disabled})
		s.lookup = func(context.Context, string, string) ([]net.IP, error) { return tc.ips, nil }
		calls := 0
		s.publicDNS.lookup = func(ctx context.Context, h string) ([]netip.Addr, time.Duration, error) {
			calls++
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, time.Second, nil
		}
		var called string
		s.direct = func(_ context.Context, _, addr string) (net.Conn, error) {
			called = addr
			return nil, errors.New("offline")
		}
		r := s.plan(t.Context(), "tcp", tc.addr)
		r.from.tailnet = tc.remote
		r.next()
		if (calls == 1) != tc.probe || tc.probe && called != "1.1.1.1:443" {
			t.Fatalf("unexpected public query %+v, calls %d, dial %s", tc, calls, called)
		}
	}
}

func TestCoalesceAndResetRealDNS(t *testing.T) {
	var calls atomic.Int32
	r := publicResolver{lookup: func(context.Context, string) ([]netip.Addr, time.Duration, error) {
		calls.Add(1)
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, time.Second, nil
	}}
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if len(r.resolve(t.Context(), "github.com")) != 1 {
				t.Error("missing answer")
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	r.reset()
	r.resolve(t.Context(), "github.com")
	if calls.Load() != 2 {
		t.Fatal("cache survived reset")
	}
	r.reset()
	r.lookup = func(context.Context, string) ([]netip.Addr, time.Duration, error) {
		calls.Add(1)
		return nil, 0, errors.New("DNS")
	}
	for range 4 {
		r.resolve(t.Context(), "github.com")
	}
	if calls.Load() != 3 {
		t.Fatal("no backoff")
	}
}

func TestPublicLookupCallerCancellationAndReset(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	resolver := publicResolver{lookup: func(ctx context.Context, _ string) ([]netip.Addr, time.Duration, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-finish:
		}
		return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, time.Second, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan []netip.Addr, 1)
	go func() { first <- resolver.resolve(ctx, "github.com") }()
	<-started
	cancel()
	if len(<-first) != 0 {
		t.Fatal("canceled caller received an answer")
	}
	close(finish)
	if len(resolver.resolve(t.Context(), "github.com")) != 1 || calls.Load() != 1 {
		t.Fatal("cancellation poisoned a shared answer")
	}
	resolver.reset()
	started = make(chan struct{})
	resolver.lookup = func(ctx context.Context, _ string) ([]netip.Addr, time.Duration, error) {
		close(started)
		<-ctx.Done()
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, time.Second, nil
	}
	go func() { first <- resolver.resolve(t.Context(), "github.com") }()
	<-started
	resolver.reset()
	if len(<-first) != 0 {
		t.Fatal("an in-flight answer survived a reset")
	}
}

func TestRecoveryRespectsRemainingDirectBudget(t *testing.T) {
	s := stub(Config{Mode: "auto", RealDNS: true, Timeout: time.Second})
	s.lookup = func(context.Context, string, string) ([]net.IP, error) { return []net.IP{net.IPv4(198, 18, 0, 1)}, nil }
	s.publicDNS.lookup = func(ctx context.Context, _ string) ([]netip.Addr, time.Duration, error) {
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	defer s.publicDNS.reset()
	r := s.plan(t.Context(), "tcp", "github.com:443")
	// Simulate a slow OS resolver leaving only a fraction of the budget.
	r.deadline = time.Now().Add(120 * time.Millisecond)
	start := time.Now()
	if r.dialDirect() != nil || r.dialed || time.Since(start) > 400*time.Millisecond {
		t.Fatal("public lookup exceeded the direct budget")
	}
}
