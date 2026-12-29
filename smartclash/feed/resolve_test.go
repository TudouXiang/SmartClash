package feed

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPinSubscriptionTarget(t *testing.T) {
	const host = "sub.example.org"
	const fake = "198.18.4.176"
	const public = "8.8.8.8"
	const other = "1.1.1.1"
	for _, test := range []struct {
		name, domain, system, secure, success string
		tried                                 []string
		want                                  error
	}{
		{"normal", host, public, "", public, []string{public}, nil},
		{"literal", public, "", "", public, []string{public}, nil},
		{"fake-ip", host, fake, public, public, []string{public}, nil},
		{"mapped-fake-ip", host, "::ffff:198.19.0.42", public, public, []string{public}, nil},
		{"fake-ip-and-public", host, fake + " " + other, public, public, []string{public}, nil},
		{"fake-ip-unresolved", host, fake, "fail", "", nil, errFakeIP},
		{"fake-literal", fake, "", "", "", nil, errAddress},
		{"local", "nas.local", "", "", "", nil, errAddress},
		{"mixed-private", host, public + " 192.168.1.2", "", "", nil, errPrivate},
		{"fake-and-private", host, fake + " 100.65.0.1", "", "", nil, errPrivate},
		{"private-fallback", host, fake, public + " 169.254.169.254", "", nil, errPrivate},
		{"synthetic-fallback", host, fake, fake, "", nil, errPrivate},
		{"dns-unavailable", host, "fail", "fail", "", nil, errDNS},
		{"dns-recovered", host, "fail", public, public, []string{public}, nil},
		{"wrong-certificate", host, other, public, public, []string{other, public}, nil},
		{"do-not-retry", host, other, other, "", []string{other}, errTLS},
		{"disconnected", host, public, "fail", "", []string{public}, errConnect},
		{"timeout", host, "9.9.9.9", "fail", "", []string{"9.9.9.9"}, errTimeout},
		{"transient-loss", host, fake, "9.9.9.9", "9.9.9.9", []string{"9.9.9.9", "9.9.9.9"}, nil},
		{"bounded-retry", host, fake, "9.9.9.9", "", []string{"9.9.9.9", "9.9.9.9"}, errTimeout},
		{"ipv6", host, fake, "2606:4700:4700::1111", "2606:4700:4700::1111", []string{"2606:4700:4700::1111"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			lookup := func(input string) resolveFunc {
				return func(_ context.Context, name string) ([]netip.Addr, error) {
					if input == "" || name != host {
						t.Fatalf("unexpected lookup %s", name)
					}
					if input == "fail" {
						return nil, errDNS
					}
					var ips []netip.Addr
					for _, raw := range strings.Fields(input) {
						ips = append(ips, netip.MustParseAddr(raw))
					}
					return ips, nil
				}
			}
			var tried []string
			connect := func(_ context.Context, network, addr, sni string) (net.Conn, error) {
				ip, port, err := net.SplitHostPort(addr)
				if err != nil || port != "8443" || network != "tcp" || sni != test.domain || !publicIP(netip.MustParseAddr(ip)) {
					t.Fatalf("invalid target %s / %s", addr, sni)
				}
				tried = append(tried, ip)
				if ip == test.success && (test.name != "transient-loss" || len(tried) == 2) {
					return nil, nil
				}
				if ip == other {
					return nil, &tls.CertificateVerificationError{Err: errors.New("mismatch")}
				}
				if ip == "9.9.9.9" {
					return nil, context.DeadlineExceeded
				}
				return nil, errors.New("connection refused")
			}
			_, err := connectSubscription(t.Context(), "tcp", net.JoinHostPort(test.domain, "8443"), lookup(test.system), lookup(test.secure), connect)
			if err != test.want || !slices.Equal(tried, test.tried) {
				t.Fatalf("got %v with attempts %v", err, tried)
			}
		})
	}
}

func TestSubscriptionErrorsAreRedacted(t *testing.T) {
	for _, reason := range []error{errAddress, errPrivate, errDNS, errFakeIP, errTLS, errConnect, errTimeout, context.DeadlineExceeded} {
		f := roundTrip(func(*http.Request) (*http.Response, error) { return nil, reason })
		_, _, err := fetch(t.Context(), "https://public.example.org/secret?token=hidden", "src", f)
		if reason == context.DeadlineExceeded {
			reason = errTimeout
		}
		if err != reason {
			t.Fatalf("wrong error category %v", err)
		}
	}
}

func TestEncryptedDNS(t *testing.T) {
	const q = `{"Status":0,"Question":{"name":"sub.example.org","type":1},"Answer":`
	const cname = `{"name":"sub.example.org.","type":5,"data":"cdn.example.org."}`
	const a = `{"name":"cdn.example.org","type":1,"data":"8.8.8.8"}`
	const aaaa = `{"Status":0,"Question":[{"name":"sub.example.org.","type":28}],"Answer":[{"name":"sub.example.org","type":28,"data":"2606:4700:4700::1111"}]}`
	for _, test := range []struct {
		name        string
		code        int
		raw, wantIP string
		want        error
	}{
		{"cname", 200, q + "[" + a + "," + cname + "]}", "8.8.8.8", nil},
		{"v6", 200, q + "[]}", "2606:4700:4700::1111", nil},
		{"private", 200, q + "[" + cname + "," + strings.ReplaceAll(a, "8.8.8.8", "127.0.0.1") + "]}", "", errPrivate},
		{"wrong-name", 200, strings.Replace(q, "sub.", "another.", 1) + "[]}", "", errDNS},
		{"loop", 200, q + "[" + strings.ReplaceAll(cname, "cdn.", "sub.") + "]}", "", errDNS},
		{"invalid", 200, q + "[" + cname + "," + strings.ReplaceAll(a, "8.8.8.8", "not-an-ip") + "]}", "", errDNS},
		{"oversized", 200, strings.Repeat(" ", 1<<16) + q + "[]}", "", errDNS},
		{"redirect", 302, q + "[" + a + "," + cname + "]}", "", errDNS},
		{"truncated", 200, strings.Replace(q, "{", `{"TC":true,`, 1) + "[]}", "", errDNS},
	} {
		t.Run(test.name, func(t *testing.T) {
			hits := 0
			mock := roundTrip(func(req *http.Request) (*http.Response, error) {
				hits++
				url := "https://resolver.example.org/query?name=sub.example.org&type=A"
				data := test.raw
				if hits == 2 && test.name == "v6" {
					url += "AAA"
					data = aaaa
				} else if hits != 1 {
					t.Fatal("unexpected second request")
				}
				if req.URL.String() != url || req.Header.Get("Accept") != "application/dns-json" || req.Header.Get("Referer") != "" || req.Header.Get("Authorization") != "" || req.Method != "GET" {
					t.Fatal("unexpected resolver request")
				}
				return reply(test.code, http.Header{"Location": {"https://127.0.0.1/"}}, data), nil
			})
			ips, err := queryResolver(t.Context(), "https://resolver.example.org/query", "sub.example.org", mock)
			if err != test.want || (test.wantIP != "" && (len(ips) != 1 || ips[0].String() != test.wantIP)) || (test.wantIP == "" && len(ips) != 0) {
				t.Fatalf("received %v / %v", ips, err)
			}
		})
	}
}

func TestPublicDNSAnswerTTL(t *testing.T) {
	const begin = `{"Status":0,"Question":{"name":"github.com","type":1},"Answer":[{"name":"github.com","type":5,"data":"cdn.example.org","TTL":6},{"name":"cdn.example.org","type":1,"data":"1.1.1.1"`
	for _, test := range []struct {
		tail    string
		seconds int
	}{
		{`,"TTL":70}]}`, 6}, {`,"TTL":2}]}`, 2}, {`}]}`, 0},
	} {
		ttl := 30 * time.Second
		ips, err := readAddresses([]byte(begin+test.tail), "github.com", 1, &ttl)
		if err != nil || len(ips) != 1 || ttl != time.Duration(test.seconds)*time.Second {
			t.Fatal(ips, err, ttl)
		}
	}
}

// Opt-in smoke test. Accept hostnames only. Never request a subscription or
// send any HTTP application data to the sites.
func TestLiveSubscriptionTLS(t *testing.T) {
	hosts := os.Getenv("SMARTCLASH_TEST_TLS_HOSTS")
	if hosts == "" {
		t.Skip("set SMARTCLASH_TEST_TLS_HOSTS for a TLS-only check")
	}
	for _, host := range strings.Split(hosts, ",") {
		if !publicHost(host) {
			t.Fatal("expected a public DNS name")
		}
		t.Run(host, func(t *testing.T) {
			conn, err := dialSubscriptionTLS(context.Background(), "tcp", net.JoinHostPort(host, "443"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			state := conn.(*tls.Conn).ConnectionState()
			remote := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr()
			if !state.HandshakeComplete || len(state.VerifiedChains) == 0 || state.PeerCertificates[0].VerifyHostname(host) != nil || !publicIP(remote) {
				t.Fatal("unexpected TLS endpoint")
			}
			t.Log(tls.VersionName(state.Version), remote)
		})
	}
}
