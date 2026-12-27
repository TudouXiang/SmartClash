package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Each SOCKS5 association has one ephemeral listener restricted to the TCP
// peer IP and a single source port. A slow name or core handshake cannot
// delay unrelated datagrams on the same association.
type association struct {
	from   origin
	s      *Server
	socket *net.UDPConn
	ctx    context.Context
	mu     sync.Mutex
	flows  map[string]chan []byte
	wg     sync.WaitGroup
}

func (s *Server) associate(control net.Conn, r *bufio.Reader, port int, from origin) {
	ip := control.LocalAddr().(*net.TCPAddr).IP.To4()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		socksReply(control, 1, 0)
		return
	}
	defer socket.Close()
	bound := socket.LocalAddr().(*net.UDPAddr).Port
	if _, err := control.Write([]byte{5, 0, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(bound >> 8), byte(bound)}); err != nil {
		return
	}
	_ = control.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(s.ctx)
	a := &association{s: s, from: from, socket: socket, ctx: ctx, flows: make(map[string]chan []byte)}
	defer a.wg.Wait()
	defer cancel()
	a.wg.Go(func() {
		_, _ = io.Copy(io.Discard, r)
		cancel()
		socket.Close()
	})
	srcIP := control.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	packet := make([]byte, 65535)
	for {
		n, client, err := socket.ReadFromUDPAddrPort(packet)
		if err != nil {
			return
		}
		if client.Addr().Unmap() != srcIP || port != 0 && int(client.Port()) != port || n < 7 || packet[0] != 0 || packet[1] != 0 || packet[2] != 0 {
			continue
		}
		b := bytes.NewReader(packet[3:n])
		h, p, err := readTarget(b)
		if err != nil || b.Len() == 0 {
			continue
		}
		addr, err := endpoint(h, strconv.Itoa(p))
		if err != nil {
			continue
		}
		if port == 0 {
			port = int(client.Port())
		}
		a.enqueue(addr, client, packet[:n-b.Len()], packet[n-b.Len():n])
	}
}

func (a *association) enqueue(address string, client netip.AddrPort, header, data []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.flows[address]
	if q == nil {
		if len(a.flows) >= 64 {
			return
		}
		select {
		case a.s.datagramSlots <- struct{}{}:
		default:
			return
		}
		q = make(chan []byte, 8)
		a.flows[address] = q
		prefix := bytes.Clone(header)
		a.wg.Go(func() {
			defer func() {
				a.mu.Lock()
				delete(a.flows, address)
				a.mu.Unlock()
				<-a.s.datagramSlots
			}()
			a.flow(address, client, prefix, q)
		})
	}
	if len(q) < cap(q) {
		q <- bytes.Clone(data)
	}
}

func (a *association) flow(address string, client netip.AddrPort, header []byte, q chan []byte) {
	var initial []byte
	select {
	case <-a.ctx.Done():
		return
	case initial = <-q:
	}
	r := a.s.plan(a.ctx, "udp", address)
	r.from = a.from
	_, p, _ := net.SplitHostPort(address)
	probe := recognizable(p, initial)
	if r.trial && !probe {
		r.trial = false
	}
	c := r.next()
	if c == nil {
		return
	}
	stop := context.AfterFunc(a.ctx, func() { c.Close() })
	defer stop()
	var answered atomic.Bool
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		packet := make([]byte, 65535)
		copy(packet, header)
		for {
			n, err := c.Read(packet[len(header):])
			if err != nil {
				return
			}
			if n == 0 {
				continue
			}
			if !answered.Load() {
				answered.Store(true)
				r.success()
			}
			if _, err = a.socket.WriteToUDPAddrPort(packet[:len(header)+n], client); err != nil {
				return
			}
		}
	}()
	defer func() { c.Close(); <-finished }()
	var timeout <-chan time.Time
	if probe {
		detect := time.NewTimer(max(r.cfg.Timeout, 2*time.Second))
		defer detect.Stop()
		timeout = detect.C
	}
	send := func(data []byte) bool {
		_ = c.SetDeadline(time.Now().Add(90 * time.Second))
		_, err := c.Write(data)
		return err == nil
	}
	if !send(initial) {
		if probe && !answered.Load() {
			r.missedDatagram()
		}
		return
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-finished:
			// A connected UDP socket may return a port-unreachable error instead
			// of timing out. A generic one-way datagram provides no such signal.
			if !answered.Load() && probe {
				r.missedDatagram()
			}
			return
		case <-timeout:
			timeout = nil
			if !answered.Load() {
				c.Close()
				<-finished
				if !answered.Load() {
					r.missedDatagram()
				}
				return
			}
		case data := <-q:
			if !send(data) {
				return
			}
		}
	}
}

func (r *attempt) missedDatagram() {
	if r.parent.Err() != nil {
		return
	}
	r.report(false, "UDP 首次请求未获应答")
	if r.directOnly || r.cfg.Mode != "auto" {
		return
	}
	if r.node == "" {
		// A trial is not a positive route cache entry. Nothing is resent. Only
		// the next new recognized session is eligible for this short experiment.
		r.s.remember(r.cfg, r.key, min(30*time.Second, r.cfg.TTL), true)
	} else {
		r.s.remember(r.cfg, r.key, 0, false)
	}
}
func recognizable(port string, b []byte) bool {
	switch port {
	case "53":
		// Single standard DNS query with an explicit, uncompressed QNAME.
		if len(b) < 17 || b[2]&0xf8 != 0 || binary.BigEndian.Uint16(b[4:6]) != 1 {
			return false
		}
		for i := 12; i < len(b) && i <= 267; {
			n := int(b[i])
			if n == 0 {
				return i+5 <= len(b)
			}
			if n > 63 {
				return false
			}
			i += n + 1
		}
	case "443":
		// Client Initial long headers only. Never classify arbitrary UDP/443
		// (or QUIC application packets) as failed requests.
		if len(b) < 1200 || b[0]&0xc0 != 0xc0 || b[5] < 8 || b[5] > 20 {
			return false
		}
		version := binary.BigEndian.Uint32(b[1:5])
		kind := b[0] & 0x30
		return version == 1 && kind == 0 || version == 0x6b3343cf && kind == 0x10
	}
	return false
}
