package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func relayForTest(t *testing.T) (*Server, <-chan Event) {
	t.Helper()
	events := make(chan Event, 16)
	cfg := Config{Mode: "auto", Report: func(e Event) { events <- e },
		Candidates: func(_, _ string) []string { return []string{"node"} },
		Dial: func(_ context.Context, _, _, _ string) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				defer b.Close()
				b.SetDeadline(time.Now().Add(3 * time.Second))
				var buf [32]byte
				if n, e := b.Read(buf[:]); e == nil {
					b.Write(buf[:n])
				}
			}()
			return a, nil
		}}
	s, err := start(0, cfg, func(user, pass string) (string, bool) {
		names := map[string]string{strings.Repeat("a", 32): "Laptop", strings.Repeat("b", 32): "Phone", strings.Repeat("c", 32): ""}
		v, ok := names[user]
		return v, ok && pass == strings.Repeat("d", 64)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, events
}

func relaySocket(t *testing.T, s *Server) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", s.exitListener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(4 * time.Second))
	return c
}
func login(t *testing.T, s *Server, device, secret byte, ok bool) net.Conn {
	t.Helper()
	c := relaySocket(t, s)
	c.Write([]byte{5, 2, 0, 2})
	if !bytes.Equal(read(t, c, 2), []byte{5, 2}) {
		t.Fatal("relay accepted anonymous SOCKS")
	}
	msg := append([]byte{1, 32}, bytes.Repeat([]byte{device}, 32)...)
	c.Write(append(append(msg, 64), bytes.Repeat([]byte{secret}, 64)...))
	answer := read(t, c, 2)
	if answer[0] != 1 || (answer[1] == 0) != ok {
		t.Fatal("incorrect authentication result")
	}
	return c
}

func expectOrigin(t *testing.T, events <-chan Event, source, device, network string, ok bool) Event {
	t.Helper()
	select {
	case e := <-events:
		if e.Source != source || e.Device != device || e.Network != network || e.OK != ok {
			t.Fatalf("wrong attribution: %+v", e)
		}
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("missing event")
		return Event{}
	}
}

func TestExitOriginTCP(t *testing.T) {
	s, events := relayForTest(t)
	// All clients share a positive route, but not its origin. Open them
	// together and send requests out of login order, including anonymous.
	s.remember(s.config.Load(), "tcp\x008.8.8.8:443", time.Minute, false)
	first, second, unknown := login(t, s, 'a', 'd', true), login(t, s, 'b', 'd', true), login(t, s, 'c', 'd', true)
	local := clientConn(t, s)
	local.Write([]byte{5, 2, 0, 2})
	if !bytes.Equal(read(t, local, 2), []byte{5, 0}) {
		t.Fatal("mixed listener changed method")
	}
	for _, tc := range []struct {
		c              net.Conn
		source, device string
	}{
		{second, "tailscale", "Phone"}, {local, "local", ""}, {first, "tailscale", "Laptop"}, {unknown, "tailscale", ""},
	} {
		tc.c.Write([]byte{5, 1, 0, 1, 8, 8, 8, 8, 1, 187, 'x'})
		b := read(t, tc.c, 11)
		if b[1] != 0 || b[10] != 'x' {
			t.Fatal("missing tunnel response")
		}
		e := expectOrigin(t, events, tc.source, tc.device, "tcp", true)
		if e.Node != "node" || !strings.Contains(e.Reason, "命中") {
			t.Fatal("expected one shared cache hit")
		}
	}
}

func TestExitOriginUDP(t *testing.T) {
	s, events := relayForTest(t)
	for _, tc := range []struct {
		c              net.Conn
		source, device string
	}{
		{login(t, s, 'a', 'd', true), "tailscale", "Laptop"}, {socksConn(t, s), "local", ""},
	} {
		tc.c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
		reply := read(t, tc.c, 10)
		udp, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IP(reply[4:8]), Port: int(binary.BigEndian.Uint16(reply[8:]))})
		if err != nil {
			t.Fatal(err)
		}
		defer udp.Close()
		udp.SetDeadline(time.Now().Add(3 * time.Second))
		for _, port := range []int{53, 443} {
			s.remember(s.config.Load(), "udp\x008.8.8.8:"+strconv.Itoa(port), time.Minute, false)
			frame := []byte{0, 0, 0, 1, 8, 8, 8, 8, byte(port >> 8), byte(port), 1, 2, 3}
			udp.Write(frame)
			if !bytes.Equal(frame, read(t, udp, len(frame))) {
				t.Fatal("bad UDP reply")
			}
			expectOrigin(t, events, tc.source, tc.device, "udp", true)
		}
	}
}
func TestExitOriginRejectsSpoofing(t *testing.T) {
	s, events := relayForTest(t)
	c := relaySocket(t, s)
	c.Write([]byte{5, 1, 0})
	if !bytes.Equal(read(t, c, 2), []byte{5, 255}) {
		t.Fatal("relay allowed no authentication")
	}
	for _, reject := range []net.Conn{c, login(t, s, 'a', 'e', false), login(t, s, 'e', 'd', false)} {
		if _, err := reject.Read(make([]byte, 1)); err != io.EOF {
			t.Fatal("relay did not close on failure")
		}
	}
	remote := login(t, s, 'b', 'd', true)
	remote.Write([]byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 80})
	if read(t, remote, 10)[1] == 0 {
		t.Fatal("private destination reached via relay")
	}
	expectOrigin(t, events, "tailscale", "Phone", "tcp", false)
	// A request to the gateway's own socket fails without touching the network.
	local := clientConn(t, s)
	io.WriteString(local, "GET http://"+s.listener.Addr().String()+"/ HTTP/1.1\r\nHost: example.org\r\nTailscale-User-Login: attacker\r\nX-Forwarded-For: 100.64.0.1\r\n\r\n")
	expectOrigin(t, events, "local", "", "tcp", false)
}
