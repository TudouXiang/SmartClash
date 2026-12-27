// Package gateway serves a loopback-only HTTP and SOCKS5 mixed port. It does
// not change the system proxy, DNS configuration, or routing tables.
package gateway

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Config is snapshotted for each new connection. Callbacks can run in
// parallel. Candidates returns an ordered list whose IDs are passed to
// Dial verbatim, with network equal to tcp or udp and a host:port target.
type Config struct {
	Mode       string
	Timeout    time.Duration
	TTL        time.Duration
	Candidates func(network, address string) []string
	Dial       func(ctx context.Context, network, id, address string) (net.Conn, error)
	Report     func(e Event)
}

type Event struct {
	Network, Address, Node, Reason string
	OK                             bool
	Duration                       time.Duration
}

type Server struct {
	listener      net.Listener
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	config        atomic.Pointer[Config]
	mu            sync.Mutex
	routes        map[string]entry
	fifo          []string
	cursor        int
	datagramSlots chan struct{}
	// Kept private to allow deterministic, network-free tests.
	lookup func(context.Context, string, string) ([]net.IP, error)
	direct func(context.Context, string, string) (net.Conn, error)
}

// Relative monotonic durations keep each entry compact and avoid clock
// corrections unexpectedly extending or expiring the entire cache.
var epoch = time.Now()

type entry struct {
	until time.Duration
	retry bool
	slot  int
}

func Start(port int, cfg Config) (*Server, error) {
	if port < 0 || port > 65535 {
		return nil, errors.New("代理端口超出有效范围")
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		return nil, errors.New("无法监听本机代理端口，请检查是否被占用")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		listener: ln, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		routes: make(map[string]entry), datagramSlots: make(chan struct{}, 256),
		lookup: net.DefaultResolver.LookupIP, direct: (&net.Dialer{}).DialContext,
	}
	s.Update(cfg)
	go s.accept()
	return s, nil
}

func (s *Server) Port() int { return s.listener.Addr().(*net.TCPAddr).Port }
func (s *Server) Close() {
	s.cancel()
	s.listener.Close()
	<-s.done
}
func (s *Server) Clear() {
	s.mu.Lock()
	s.reset()
	// Reject stale reports from sessions opened before this clear.
	next := *s.config.Load()
	s.config.Store(&next)
	s.mu.Unlock()
}
func (s *Server) reset() {
	clear(s.routes)
	s.fifo = nil
	s.cursor = 0
}
func (s *Server) Update(cfg Config) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 1500 * time.Millisecond
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 5 * time.Minute
	}
	if cfg.Mode != "auto" && cfg.Mode != "proxy" {
		cfg.Mode = "direct"
	}
	s.mu.Lock()
	prev := s.config.Swap(&cfg)
	if prev != nil && (prev.Mode != cfg.Mode || prev.TTL != cfg.TTL) {
		s.reset()
	}
	s.mu.Unlock()
}
func (s *Server) Cached(network, address string) bool {
	e := s.route(network + "\x00" + address)
	return !e.retry && e.until != 0
}
func (s *Server) route(key string) entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.routes[key]
	if ok && time.Since(epoch) >= v.until {
		delete(s.routes, key)
		return entry{}
	}
	return v
}
func (s *Server) remember(cfg *Config, key string, ttl time.Duration, trial bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg != s.config.Load() {
		return
	}
	if ttl <= 0 {
		delete(s.routes, key)
		return
	}
	// Bound insert time as well as memory. A full-table sweep here can
	// delay every new socket behind the shared lock under high churn.
	const capacity = 4096
	e, exists := s.routes[key]
	if !exists {
		if len(s.fifo) < capacity {
			e.slot = len(s.fifo)
			s.fifo = append(s.fifo, key)
		} else {
			e.slot = s.cursor
			old := s.fifo[s.cursor]
			// A previous TTL may have expired and the same key been reinserted.
			if prev, ok := s.routes[old]; ok && prev.slot == s.cursor {
				delete(s.routes, old)
			}
			s.fifo[s.cursor] = key
			s.cursor = (s.cursor + 1) % capacity
		}
	}
	e.until = time.Since(epoch) + ttl
	e.retry = trial
	s.routes[key] = e
}

func (s *Server) accept() {
	defer close(s.done)
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 512)
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
				defer c.Close()
				stop := context.AfterFunc(s.ctx, func() { c.Close() })
				defer stop()
				_ = c.SetDeadline(time.Now().Add(15 * time.Second))
				s.handle(c)
			})
		default:
			c.Close()
		}
	}
}
