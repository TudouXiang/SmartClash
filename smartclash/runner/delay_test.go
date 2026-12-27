package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A single VLESS request, with no external controller or DNS. Verify that
// the request is actually routed over the requested node's authenticated hop.
func probeBridge(t *testing.T, dst string, handle func(net.Conn)) *Core {
	t.Helper()
	ln, err := reserve()
	if err != nil {
		t.Fatal(err)
	}
	c := &Core{
		ingress: ln.Addr().String(), secret: "controller-secret",
		users: map[string][16]byte{"other": {1}, "selected": {2}},
	}
	want, err := header(c.users["selected"], dst, false)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		got := make([]byte, len(want))
		if _, err = io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
			t.Error("wrong outbound or target")
			return
		}
		if _, err = conn.Write([]byte{0, 0}); err != nil {
			t.Error(err)
			return
		}
		handle(conn)
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return c
}

func TestDelayValidatesTargetResponse(t *testing.T) {
	for _, tc := range []struct {
		host, path string
		status     int
		want       string
	}{
		{"cp.cloudflare.com", "/generate_204", 204, ""},
		{"cp.cloudflare.com", "/generate_204", 200, "http_200"},
		{"www.gstatic.com", "/generate_204", 302, "http_302"},
		{"api.github.com", "/", 200, ""},
		{"api.github.com", "/", 401, "http_401"},
		{"api.github.com", "/", 403, "http_403"},
		{"api.github.com.invalid", "/", 401, "http_401"},
		{"www.msftconnecttest.com", "/connecttest.txt", 200, ""},
		{"portal.invalid", "/connecttest.txt", 200, "http_200"},
		{"www.msftconnecttest.com", "/connecttest.txt", 204, "http_204"},
		{"status.invalid", "/", 503, "http_503"},
		{"status.invalid", "/", 404, "http_404"},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.host, tc.status), func(t *testing.T) {
			c := probeBridge(t, tc.host+":80", func(s net.Conn) {
				req, err := http.ReadRequest(bufio.NewReader(s))
				if err != nil {
					t.Error(err)
					return
				}
				if req.Method != http.MethodHead || req.Host != tc.host || req.URL.Path != tc.path ||
					req.Header.Get("Authorization") != "" || req.Header.Get("Proxy-Authorization") != "" || req.Header.Get("Cookie") != "" {
					t.Error("invalid probe or leaked credentials")
				}
				ct := "text/plain"
				if tc.host == "portal.invalid" {
					ct = "text/html; charset=utf-8"
				}
				fmt.Fprintf(s, "HTTP/1.1 %d Status\r\nContent-Type: %s\r\nLocation: http://login.invalid/\r\n\r\n", tc.status, ct)
			})
			d, err := c.Delay(t.Context(), "selected", "http://"+tc.host+tc.path+"?key=probe-secret")
			if FailureReason(err) != tc.want || (tc.want == "" && d < time.Millisecond) || (tc.want != "" && d != 0) {
				t.Fatalf("delay=%v error=%v reason=%q, want %q", d, err, FailureReason(err), tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("probe error contains a secret")
			}
		})
	}
}

func TestDelayErrors(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		c := probeBridge(t, "test.invalid:80", func(s net.Conn) {
			// Block until the client closes the connection.
			if _, err := io.Copy(io.Discard, s); FailureReason(err) == "timeout" {
				t.Error("stale probe connection")
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if d, err := c.Delay(ctx, "selected", "http://test.invalid"); d != 0 || FailureReason(err) != "timeout" {
			t.Fatalf("got %v, %v", d, err)
		}
	})
	t.Run("cancel-in-handshake", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := probeBridge(t, "test.invalid:443", func(s net.Conn) {
			var initial [5]byte
			if _, err := io.ReadFull(s, initial[:]); err != nil {
				t.Error(err)
			}
			cancel()
			if _, err := io.Copy(io.Discard, s); FailureReason(err) == "timeout" {
				t.Error("stale TLS handshake after cancellation")
			}
		})
		if d, err := c.Delay(ctx, "selected", "https://test.invalid"); d != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, %v", d, err)
		}
	})
	t.Run("tls", func(t *testing.T) {
		c := probeBridge(t, "test.invalid:443", func(s net.Conn) {
			var initial [5]byte
			io.ReadFull(s, initial[:])
			io.WriteString(s, "HTTP/1.1 200 OK\r\n\r\n")
		})
		if d, err := c.Delay(t.Context(), "selected", "https://test.invalid/"); d != 0 || FailureReason(err) != "tls" {
			t.Fatalf("got %v, %v", d, err)
		}
	})
	t.Run("closed", func(t *testing.T) {
		c := probeBridge(t, "test.invalid:80", func(s net.Conn) {
			http.ReadRequest(bufio.NewReader(s))
		})
		if d, err := c.Delay(t.Context(), "selected", "http://test.invalid/"); d != 0 || FailureReason(err) != "connect" {
			t.Fatalf("got %v, %v", d, err)
		}
	})
}

func TestDelayRejectsUnsafeTargets(t *testing.T) {
	c := &Core{users: map[string][16]byte{"selected": {}}, ingress: "127.0.0.1:1234", endpoint: "127.0.0.1:1235"}
	for _, target := range []string{
		"http://localhost:1234/", "http://127.0.0.1:01235/version", "https://username:secret@example.invalid",
		"https://abc\r\nx:secret", "ftp://test.invalid", "http://", "https://test.invalid:65536/",
	} {
		if d, err := c.Delay(t.Context(), "selected", target); d != 0 || err != errDelay {
			t.Errorf("expected sanitized rejection, got %v, %v", d, err)
		}
	}
	if _, err := c.Delay(t.Context(), "missing", "http://test.invalid"); FailureReason(err) != "core" {
		t.Fatalf("unknown node: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Delay(ctx, "selected", "http://test.invalid"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestFailureReason(t *testing.T) {
	if FailureReason(nil) != "" {
		t.Fatal("nil error should have no failure reason")
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "no such host"}, "dns"},
		{context.DeadlineExceeded, "timeout"},
		{io.ErrUnexpectedEOF, "connect"},
		{tls.RecordHeaderError{}, "tls"},
		{errNode, "core"},
		{errors.New("private upstream error"), "unknown"},
		{delayFailure("http_503"), "http_503"},
	} {
		if got := FailureReason(fmt.Errorf("wrapped: %w", tc.err)); got != tc.want {
			t.Errorf("want %q, got %q", tc.want, got)
		}
	}
}

// Verify that real Mihomo routes the same probe target through two different
// HTTP proxy stubs, and that an HTTP error cannot become a positive sample.
func TestCoreDelaySelectedNode(t *testing.T) {
	testBinary(t)
	proxy := func(id string, status int) Node {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect || r.Host != "probe.invalid:80" {
				t.Error("invalid proxy request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			s.SetDeadline(time.Now().Add(3 * time.Second))
			io.WriteString(s, "HTTP/1.1 200 Connection Established\r\n\r\n")
			if req, err := http.ReadRequest(rw.Reader); err != nil || req.Method != http.MethodHead {
				t.Error("expected HEAD through tunnel")
				return
			}
			fmt.Fprintf(s, "HTTP/1.1 %d Status\r\n\r\n", status)
		}))
		t.Cleanup(server.Close)
		addr := server.Listener.Addr().(*net.TCPAddr)
		return Node{id, map[string]any{"type": "http", "server": addr.IP.String(), "port": addr.Port}}
	}
	c, err := Start(t.Context(), t.TempDir(), []Node{proxy("healthy", 204), proxy("failed", 503)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for id, want := range map[string]string{"healthy": "", "failed": "http_503"} {
		d, err := c.Delay(t.Context(), id, "http://probe.invalid/generate_204")
		if FailureReason(err) != want || (want == "" && d < time.Millisecond) || (want != "" && d != 0) {
			t.Fatalf("%s: got %v, %v", id, d, err)
		}
	}
}
