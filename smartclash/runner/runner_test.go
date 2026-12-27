package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConfigIsolation(t *testing.T) {
	c := &Core{users: map[string][16]byte{}, secret: "core-secret", endpoint: "127.0.0.1:5555"}
	node := Node{"a", map[string]any{"type": "socks5", "name": "hidden,rule", "server": "127.0.0.1", "port": 3000}}
	data, err := c.config([]Node{node}, 5444)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Rules     []string
		Listeners []struct {
			Listen string
			Port   int
		}
	}
	if json.Unmarshal(data, &got) != nil || len(got.Listeners) != 1 || got.Listeners[0].Listen != "127.0.0.1" || got.Listeners[0].Port != 5444 || strings.Join(got.Rules, ":") != "IN-USER,sc-a,sc-a:MATCH,REJECT" || node.Proxy["name"] != "hidden,rule" {
		t.Fatal("config not isolated")
	}
	for _, id := range []string{"a", "bad,id", "x/path", ""} {
		node.ID = id
		if _, err := c.config([]Node{node}, 6000); err == nil {
			t.Fatal("invalid or duplicate route")
		}
	}
}

func TestHeader(t *testing.T) {
	for _, tc := range []struct {
		host string
		kind byte
	}{
		{"[::1]:123", 3}, {"127.0.0.1:123", 1}, {"example.invalid:123", 2},
	} {
		b, err := header([16]byte{}, tc.host, true)
		if err != nil || b[21] != tc.kind || b[18] != 2 || b[20] != 123 {
			t.Fatal(tc.host)
		}
	}
	for _, bad := range []string{":8", "x:0", "x:65536", "a b:80", "[fe80::1%eth0]:1", strings.Repeat("x", 256) + ":12"} {
		if _, err := header([16]byte{}, bad, false); err == nil {
			t.Fatal("accepted invalid address")
		}
	}
}

func TestPacketFrames(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	a.SetDeadline(time.Now().Add(2 * time.Second))
	go func() { b.Write([]byte{0, 0, 0, 3, 'a', 'b', 'c', 0, 1, 'x'}) }()
	c := bridgeConn{Conn: a, udp: true}
	buf := make([]byte, 1)
	for _, want := range []byte{'a', 'x'} {
		if n, err := c.Read(buf); err != nil || n != 1 || buf[0] != want {
			t.Fatalf("broken packet boundary n=%d, err=%v", n, err)
		}
	}
	if _, err := c.Write(make([]byte, 65536)); err == nil {
		t.Fatal("accepted oversized packet")
	}
}

func TestBinaryAndCancellation(t *testing.T) {
	t.Setenv("SMARTCLASH_MIHOMO", t.TempDir()+"/missing")
	if Binary() != "" {
		t.Fatal("silent binary fallback")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Start(ctx, t.TempDir(), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Start(t.Context(), t.TempDir(), []Node{{ID: "a"}}); err == nil {
		t.Fatal("expected missing binary")
	}
}

// Tests below opt in only when explicitly asked. They start their own core
// and listen exclusively on loopback. Never borrow a controller or proxy.
func testBinary(t *testing.T) {
	t.Helper()
	if os.Getenv("SMARTCLASH_TEST_CORE") != "1" {
		t.Skip("set SMARTCLASH_TEST_CORE=1 to use an installed Mihomo")
	}
	if Binary() == "" {
		t.Fatal("Mihomo not found")
	}
}

func testProxy(t *testing.T, id string) Node {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(brw, "HTTP/1.1 200 OK\r\n\r\n")
		brw.Flush()
		if _, err = brw.ReadByte(); err == nil {
			io.WriteString(conn, id)
		}
	}))
	t.Cleanup(s.Close)
	peer := s.Listener.Addr().(*net.TCPAddr)
	return Node{id, map[string]any{"type": "http", "server": peer.IP.String(), "port": peer.Port}}
}

func TestCoreLocal(t *testing.T) {
	testBinary(t)
	t.Setenv("CLASH_CONFIG_STRING", "ignored")
	dir := t.TempDir()
	nodes := []Node{testProxy(t, "one"), testProxy(t, "two"), {"plain", map[string]any{"type": "direct", "udp": true}}}
	ctx, cancel := context.WithCancel(t.Context())
	c, err := Start(ctx, dir, nodes)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Alive() {
		t.Fatal("startup context used for child lifetime")
	}
	if _, err = c.Dial(t.Context(), "missing", "127.0.0.1:1"); err == nil {
		t.Fatal("unknown node accepted")
	}

	// Exchange concurrent streams through two independent HTTP proxy stubs.
	// Each stub sends its own identity after a one-byte request.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		id := nodes[i%2].ID
		wg.Go(func() {
			s, err := c.Dial(t.Context(), id, "127.0.0.1:12345")
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			s.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err = s.Write([]byte{'x'}); err != nil {
				t.Error(err)
				return
			}
			var b [3]byte
			if _, err = io.ReadFull(s, b[:]); err != nil || string(b[:]) != id {
				t.Errorf("route %s, got %q, %v", id, b, err)
			}
		})
	}
	wg.Wait()

	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	go func() {
		var b [2048]byte
		for {
			n, remote, err := peer.ReadFrom(b[:])
			if err != nil {
				return
			}
			peer.WriteTo(b[:n], remote)
		}
	}()
	udp, err := c.Packet(t.Context(), "plain", peer.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	udp.SetDeadline(time.Now().Add(5 * time.Second))
	for _, n := range []int{4, 1300, 256} {
		b := bytes.Repeat([]byte("x"), n)
		if _, err = udp.Write(b); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		if count, err := udp.Read(buf); err != nil || !bytes.Equal(buf[:count], b) {
			t.Fatalf("udp echo size %d, %v", count, err)
		}
	}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer httpServer.Close()
	if d, err := c.Delay(t.Context(), "plain", httpServer.URL); err != nil || d < time.Millisecond {
		t.Fatalf("delay %v, %v", d, err)
	}
	if _, err := c.Delay(t.Context(), "missing", "http://127.0.0.1"); err == nil {
		t.Fatal("invalid delay")
	}
	c.Close()
	if c.Alive() {
		t.Fatal("stale alive state")
	}
	for _, addr := range []string{c.ingress, c.endpoint} {
		if s, err := net.DialTimeout("tcp4", addr, 150*time.Millisecond); err == nil {
			s.Close()
			t.Fatal("listener still active")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatal("leftover runtime directory")
	}
}

func TestCoreBootFailure(t *testing.T) {
	testBinary(t)
	dir := t.TempDir()
	_, err := Start(t.Context(), dir, []Node{{"bad", map[string]any{"type": "secret-stub-value"}}})
	if err == nil || strings.Contains(err.Error(), "secret-stub-value") {
		t.Fatal("invalid startup result")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatal("leftover failed launch")
	}
}

// Exit the host without calling Close. This exercises Job Object inheritance
// and Linux Pdeathsig rather than the normal orderly shutdown path.
func TestCoreParentExit(t *testing.T) {
	testBinary(t)
	if dir := os.Getenv("SC_RUNNER_EXIT_TEST_DIR"); dir != "" {
		core, err := Start(t.Context(), dir, []Node{{"solo", map[string]any{"type": "direct"}}})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(core.ingress, core.endpoint)
		os.Exit(0)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCoreParentExit$")
	cmd.Env = append(os.Environ(), "SC_RUNNER_EXIT_TEST_DIR="+t.TempDir())
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	ports := strings.Fields(string(raw))
	if len(ports) != 2 {
		t.Fatal("no child endpoints")
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, addr := range ports {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Fatal("non-local test endpoint")
		}
		for {
			conn, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
			if err != nil {
				break
			}
			conn.Close()
			if time.Now().After(deadline) {
				t.Fatal("isolated child survived its parent")
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
}

func BenchmarkNodeConfig(b *testing.B) {
	nodes := make([]Node, 500)
	for i := range nodes {
		nodes[i] = Node{strconv.Itoa(i), map[string]any{"type": "http", "server": "127.0.0.1", "port": 1001}}
	}
	for b.Loop() {
		c := &Core{users: make(map[string][16]byte, len(nodes))}
		if _, err := c.config(nodes, 9000); err != nil {
			b.Fatal(err)
		}
	}
}
func BenchmarkHeader(b *testing.B) {
	for b.Loop() {
		_, _ = header([16]byte{}, "example.invalid:443", false)
	}
}

func BenchmarkBinaryDetection(b *testing.B) {
	for b.Loop() {
		_ = Binary()
	}
}
