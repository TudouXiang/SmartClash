package feed

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Clash's synthetic addresses are also a reserved benchmarking range. A
// synthetic answer is a signal to re-resolve, never a permitted destination.
var fakeRange = netip.MustParsePrefix("198.18.0.0/15")

type resolveFunc func(context.Context, string) ([]netip.Addr, error)
type connectFunc func(context.Context, string, string, string) (net.Conn, error)

func systemLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func dialSubscriptionTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return connectSubscription(ctx, network, addr, systemLookup, secureLookup, connectTLS)
}

func connectTLS(ctx context.Context, network, addr, host string) (net.Conn, error) {
	// Dial the validated address but verify the original subscription hostname.
	// No HTTP header, path or query is written until the handshake succeeds.
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3500 * time.Millisecond}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	return d.DialContext(ctx, network, addr)
}

func connectSubscription(ctx context.Context, network, addr string, system, secure resolveFunc, connect connectFunc) (net.Conn, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !publicHost(host) {
		return nil, errAddress
	}
	host = strings.TrimSuffix(host, ".")
	literal, err := netip.ParseAddr(host)
	isLiteral := err == nil
	ips := []netip.Addr{literal}
	if !isLiteral {
		ips, err = system(ctx, host)
		if err != nil {
			ips = nil
		}
	}
	fake := false
	for _, ip := range ips {
		if fakeRange.Contains(ip.Unmap()) {
			fake = true
			continue
		}
		// A private answer never triggers external DNS for that name.
		if !publicIP(ip) {
			return nil, errPrivate
		}
	}
	var tried []netip.Addr
	var timedOut netip.Addr
	failure := errDNS
	if fake {
		ips = nil
		failure = errFakeIP
	}
	for pass := 0; pass < 3; pass++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pass == 1 {
			if isLiteral {
				break
			}
			// Retry DNS only for an unavailable resolver, synthetic answers
			// or a failed TLS connection. Do not repeat an HTTP request.
			ips, err = secure(ctx, host)
			if errors.Is(err, errPrivate) {
				return nil, errPrivate
			}
			if err != nil {
				break
			}
			for _, ip := range ips {
				if !publicIP(ip) {
					return nil, errPrivate
				}
			}
		}
		// Allow one final TLS handshake after transient loss, only when
		// secure DNS confirms the timed-out address. Never retry a bad
		// certificate or a request whose HTTP data has already been sent.
		if pass == 2 {
			if failure != errTimeout || !slices.Contains(ips, timedOut) {
				break
			}
			ips = []netip.Addr{timedOut}
		}
		for _, ip := range ips {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			ip = ip.Unmap()
			if pass != 2 && slices.Contains(tried, ip) {
				continue
			}
			tried = append(tried, ip)
			conn, err := connect(ctx, network, net.JoinHostPort(ip.String(), port), host)
			if err == nil {
				return conn, nil
			}
			var certErr *tls.CertificateVerificationError
			if errors.As(err, &certErr) {
				failure = errTLS
			} else if failure != errTLS && errors.Is(err, context.DeadlineExceeded) {
				timedOut = ip
				failure = errTimeout
			} else if failure != errTLS && failure != errTimeout {
				failure = errConnect
			}
			if pass == 0 && len(tried) >= 2 {
				break
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, failure
}

type resolver struct{ endpoint, bootstrap string }

// Contact resolvers by their own public service addresses so a local DNS
// interceptor cannot answer for the DoH hostname itself. Each request retains
// normal HTTPS hostname validation and bypasses proxy environment variables.
var resolvers = []resolver{
	{"https://dns.alidns.com/resolve", "223.5.5.5:443"},
	{"https://cloudflare-dns.com/dns-query", "1.1.1.1:443"},
}

func secureLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	for _, r := range resolvers {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		transport := &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, r.bootstrap)
			},
			TLSHandshakeTimeout:    3 * time.Second,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 16 << 10,
		}
		ips, err := queryResolver(ctx, r.endpoint, host, transport)
		if err == nil || errors.Is(err, errPrivate) {
			return ips, err
		}
	}
	return nil, errDNS
}

type record struct {
	Name string
	Type int
	Data string
	TTL  uint32
}

func queryResolver(ctx context.Context, endpoint, host string, transport http.RoundTripper) ([]netip.Addr, error) {
	return queryWithTTL(ctx, endpoint, host, transport, nil)
}

// Use an independent, certificate-verified connection for the explicit
// Fake-IP recovery option. Only this transport can keep the resolver warm.
var publicTransport = &http.Transport{
	DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, resolvers[0].bootstrap)
	},
	IdleConnTimeout: 30 * time.Second, MaxConnsPerHost: 2,
	MaxResponseHeaderBytes: 16 << 10, ForceAttemptHTTP2: true,
}

// LookupPublic is only called for explicitly permitted public names. Return
// the shortest TTL in the answer chain, including aliases, capped at 30s.
func LookupPublic(ctx context.Context, host string) ([]netip.Addr, time.Duration, error) {
	if !publicHost(host) {
		return nil, 0, errAddress
	}
	ttl := 30 * time.Second
	ips, err := queryWithTTL(ctx, resolvers[0].endpoint, host, publicTransport, &ttl)
	return ips, ttl, err
}

func queryWithTTL(ctx context.Context, endpoint, host string, transport http.RoundTripper, ttl *time.Duration) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, q := range []struct {
		kind string
		code int
	}{{"A", 1}, {"AAAA", 28}} {
		// Only the DNS name crosses this boundary, never the subscription URL.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?name="+url.QueryEscape(host)+"&type="+q.kind, nil)
		if err != nil {
			return nil, errDNS
		}
		req.Header.Set("Accept", "application/dns-json")
		resp, err := transport.RoundTrip(req) // redirects are never followed
		if err != nil {
			return nil, errDNS
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (32<<10)+1))
		resp.Body.Close()
		if err != nil || len(raw) > 32<<10 || resp.StatusCode != http.StatusOK {
			return nil, errDNS
		}
		ips, err := readAddresses(raw, host, q.code, ttl)
		if err != nil || len(ips) > 0 {
			return ips, err
		}
	}
	return nil, errDNS
}

func readAddresses(raw []byte, host string, kind int, ttl *time.Duration) ([]netip.Addr, error) {
	var answer struct {
		Status   *int
		TC       bool
		Question json.RawMessage
		Answer   []record
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Status == nil || *answer.Status != 0 || answer.TC {
		return nil, errDNS
	}
	var question record
	if len(answer.Question) > 0 && answer.Question[0] == '[' {
		var arr []record
		if json.Unmarshal(answer.Question, &arr) != nil || len(arr) != 1 {
			return nil, errDNS
		}
		question = arr[0]
	} else if json.Unmarshal(answer.Question, &question) != nil {
		return nil, errDNS
	}
	domain := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".") }
	if question.Type != kind || domain(question.Name) != domain(host) {
		return nil, errDNS
	}
	owner := domain(host)
	for depth := 0; depth < 10; depth++ {
		next := ""
		var ips []netip.Addr
		for _, rr := range answer.Answer {
			if domain(rr.Name) != owner {
				continue
			}
			if ttl != nil && (rr.Type == 5 || rr.Type == kind) {
				*ttl = min(*ttl, time.Duration(rr.TTL)*time.Second)
			}
			if rr.Type == 5 {
				if next != "" && next != domain(rr.Data) {
					return nil, errDNS
				}
				next = domain(rr.Data)
				continue
			}
			if rr.Type != kind {
				continue
			}
			ip, err := netip.ParseAddr(rr.Data)
			if err != nil || ip.Is4() != (kind == 1) {
				return nil, errDNS
			}
			if !publicIP(ip) {
				return nil, errPrivate
			}
			ips = append(ips, ip)
		}
		if next == "" {
			return ips, nil
		}
		if !publicHost(next) || len(ips) > 0 {
			return nil, errDNS
		}
		owner = next
	}
	return nil, errDNS
}
