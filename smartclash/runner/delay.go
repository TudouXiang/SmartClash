package runner

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Keep request URLs, peer addresses and server-controlled error text out of
// logs and API payloads. Only a bounded set of reasons crosses this boundary.
type delayFailure string

func (f delayFailure) Error() string { return errDelay.Error() + " (" + string(f) + ")" }

// FailureReason returns a stable key for the UI. A proxy may close the VLESS
// stream without exposing the upstream cause, so never infer DNS from an EOF.
func FailureReason(err error) string {
	if err == nil {
		return ""
	}
	var failure delayFailure
	var dns *net.DNSError
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var op *net.OpError
	var timeout net.Error
	switch {
	case errors.As(err, &failure):
		return string(failure)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.Is(err, errNode), errors.Is(err, errFrame), errors.Is(err, errBoot):
		return "core"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &certificate), errors.As(err, &record), strings.HasPrefix(err.Error(), "tls:"):
		return "tls"
	case errors.As(err, &op):
		if op.Op == "remote error" && op.Err != nil && strings.HasPrefix(op.Err.Error(), "tls:") {
			return "tls"
		}
		return "connect"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return "connect"
	default:
		return "unknown"
	}
}

func expectedResponse(u *url.URL, res *http.Response) bool {
	code := res.StatusCode
	switch {
	case u.Path == "/generate_204":
		return code == http.StatusNoContent
	case u.Path == "/connecttest.txt", strings.EqualFold(u.Hostname(), "api.github.com"):
		// Both endpoints are public. Reject authentication challenges and
		// captive portals that substitute an HTML login page with HTTP 200.
		media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
		return code == http.StatusOK && !strings.EqualFold(strings.TrimSpace(media), "text/html")
	default:
		return code >= 200 && code < 300
	}
}

// Delay measures one cold HEAD through the chosen outbound, including setup
// and TLS. Mihomo's /delay can return a positive time for an unexpected HTTP
// status, so inspect the target's response directly over the private bridge.
func (c *Core) Delay(ctx context.Context, id, targetURL string) (time.Duration, error) {
	if !c.Alive() {
		return 0, errNode
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil || req.URL.User != nil || req.URL.Hostname() == "" ||
		(req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return 0, errDelay
	}
	// Targets come from the fixed probe list. Also reject aliases of either
	// local control port without resolving any target name on the host.
	port := req.URL.Port()
	if port == "" {
		port = "80"
		if req.URL.Scheme == "https" {
			port = "443"
		}
	} else {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return 0, errDelay
		}
		port = strconv.FormatUint(n, 10)
	}
	if strings.HasSuffix(c.ingress, ":"+port) || strings.HasSuffix(c.endpoint, ":"+port) {
		return 0, errDelay
	}
	// Retain ownership of the socket, including while Transport performs a
	// TLS handshake on a detached dial context. Cancellation must close it.
	start := time.Now()
	conn, err := c.Dial(ctx, id, net.JoinHostPort(req.URL.Hostname(), port))
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, delayFailure(FailureReason(err))
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	// A private, single-use transport never picks up system proxy settings,
	// credentials, cookies or a warm connection belonging to another node.
	tr := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10,
		DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}
	res, err := tr.RoundTrip(req) // a single exchange, never follow redirects
	elapsed := time.Since(start)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if !c.Alive() {
			return 0, errNode
		}
		return 0, delayFailure(FailureReason(err))
	}
	res.Body.Close()
	if !expectedResponse(req.URL, res) {
		return 0, delayFailure("http_" + strconv.Itoa(res.StatusCode))
	}
	return max(time.Millisecond, elapsed.Truncate(time.Millisecond)), nil
}
