package smartclash

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"smartclash.app/smartclash/feed"
)

// An isolated SOCKS endpoint responds with its own node ID. The TEST-NET
// destination is only carried in SOCKS headers. The stub never dials it.
func localExit(t *testing.T, source, id, region string) feed.Node {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() { l.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				var b [256]byte
				if _, err := io.ReadFull(conn, b[:2]); err != nil || b[0] != 5 {
					return
				}
				methods := b[:int(b[1])]
				if _, err := io.ReadFull(conn, methods); err != nil || !bytes.Contains(methods, []byte{0}) {
					return
				}
				conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, b[:4]); err != nil || b[0] != 5 {
					return
				}
				cmd := b[1]
				n := 6
				switch b[3] {
				case 1:
				case 3:
					if _, err := io.ReadFull(conn, b[:1]); err != nil {
						return
					}
					n = int(b[0]) + 2
				case 4:
					n = 18
				default:
					return
				}
				if n > len(b) {
					return
				}
				if _, err := io.ReadFull(conn, b[:n]); err != nil {
					return
				}
				reply := []byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}
				switch cmd {
				case 1:
					conn.Write(reply)
					r, err := http.ReadRequest(bufio.NewReader(conn))
					if err != nil {
						return
					}
					r.Body.Close()
					fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(id), id)
				case 3:
					packet, err := net.ListenPacket("udp4", "127.0.0.1:0")
					if err != nil {
						return
					}
					defer packet.Close()
					packet.SetDeadline(time.Now().Add(6 * time.Second))
					binary.BigEndian.PutUint16(reply[8:], uint16(packet.LocalAddr().(*net.UDPAddr).Port))
					conn.Write(reply)
					n, addr, err := packet.ReadFrom(b[:])
					if err != nil || n != 14 || b[3] != 1 || string(b[10:n]) != "test" {
						return
					}
					packet.WriteTo(append(b[:10], id...), addr)
					io.Copy(io.Discard, conn)
				}
			})
		}
	})
	return feed.Node{ID: id, Name: id, Source: source, Region: region, Type: "socks5", UDP: true,
		Proxy: map[string]any{"server": "127.0.0.1", "type": "socks5", "port": l.Addr().(*net.TCPAddr).Port, "udp": true}}
}

func udpExit(t *testing.T, address string, target byte) string {
	t.Helper()
	c, err := net.DialTimeout("tcp4", address, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(7 * time.Second))
	c.Write([]byte{5, 1, 0, 5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	var reply [12]byte
	if _, err = io.ReadFull(c, reply[:]); err != nil || reply[1] != 0 || reply[3] != 0 {
		t.Fatalf("SOCKS UDP association failed: %v", err)
	}
	p, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(reply[10:]))})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetDeadline(time.Now().Add(6 * time.Second))
	route := []byte{0, 0, 0, 1, 203, 0, 113, target, 1, 187}
	if _, err = p.Write(append(route, []byte("test")...)); err != nil {
		t.Fatal(err)
	}
	var buf [256]byte
	n, err := p.Read(buf[:])
	if err != nil || n <= len(route) || !bytes.Equal(buf[:len(route)], route) {
		t.Fatalf("UDP route failed: n=%d err=%v", n, err)
	}
	return string(buf[len(route):n])
}

func TestSmartClashCoreRouting(t *testing.T) {
	if os.Getenv("SMARTCLASH_TEST_CORE") != "1" {
		t.Skip("set SMARTCLASH_TEST_CORE=1 to exercise an installed Mihomo")
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	address := probe.Addr().String()
	probe.Close()
	c := initial(port)
	c.Enabled = true
	c.Preferences.Mode = "proxy"
	c.Preferences.Rounds = 2
	c.Sources = []Source{
		{ID: "s1", Name: "First", Nodes: []feed.Node{localExit(t, "s1", "jp", "日本"), localExit(t, "s1", "sg", "新加坡")}},
		{ID: "s2", Name: "Second", Nodes: []feed.Node{localExit(t, "s2", "us", "美国")}},
	}
	c.Groups = []Group{
		{ID: "mixed", Name: "Primary", Auto: true, Regions: []string{"日本", "美国"}, Limit: 150, Style: "speed"},
		{ID: "spare", Name: "Standby", Auto: true, Regions: []string{"新加坡"}, Limit: 200, Style: "speed"},
	}
	c.Rules = []Rule{{Site: "203.0.113.10", Groups: []string{"spare"}}}
	s := Open(t.TempDir(), port)
	defer s.Close()
	s.Run()
	install := func(cfg config, reason string) error {
		s.tx.Lock()
		defer s.tx.Unlock()
		err := s.install(cfg, true, reason)
		s.nextProbe = time.Now().Add(time.Hour) // no external health probes
		return err
	}
	if err := install(c, "apply"); err != nil {
		t.Fatal(err)
	}
	rt := s.live.Load().rt
	sample := func(id string, ms int) { rt.sample(id, ms, time.Now().Unix()) }
	u := &url.URL{Scheme: "http", Host: address}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}, Timeout: 7 * time.Second}
	check := func(target byte, want string) {
		t.Helper()
		resp, err := client.Get(fmt.Sprintf("http://203.0.113.%d/route", target))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || string(b) != want {
			t.Fatalf("target %d expected %s, got %q (%d): %v", target, want, b, resp.StatusCode, err)
		}
	}
	for range 2 {
		sample("jp", 43)
		sample("us", 122)
		sample("sg", 20)
	}
	check(9, "jp")
	check(10, "sg")
	if got := udpExit(t, address, 9); got != "jp" {
		t.Fatalf("UDP primary used %s", got)
	}
	if got := udpExit(t, address, 10); got != "sg" {
		t.Fatalf("UDP site rule used %s", got)
	}
	for range 2 {
		sample("jp", 240)
	}
	check(9, "us")
	for range 2 {
		sample("us", 230)
	}
	check(9, "sg")
	if got := udpExit(t, address, 9); got != "sg" {
		t.Fatalf("UDP failover used %s", got)
	}
	sample("jp", 42)
	check(9, "sg")
	sample("jp", 42)
	check(9, "jp")
	check(10, "sg")
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	before := s.live.Load()
	blocked := c
	blocked.Preferences.Port = busy.Addr().(*net.TCPAddr).Port
	if err := install(blocked, "settings"); err == nil || s.live.Load() != before {
		t.Fatal("failed switch changed the live service")
	}
	check(9, "jp")
}
