package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

var fakeIP = netip.MustParsePrefix("198.18.0.0/15")

var nonPublic = [...]netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT, including the tailnet
	netip.MustParsePrefix("0.0.0.0/8"),
	fakeIP, // literal fake-IP targets belong to the local resolver
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("fec0::/10"),
}

func protectedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return true
	}
	for _, block := range nonPublic {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}
func protectedName(host string) bool {
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{"localhost", "local", "lan", "internal", "localdomain", "home", "arpa", "ts.net", "tailscale.com", "tailscale.io", "tailscale.net"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// All protocols use the same canonical address form for eligibility and
// failure memory. In particular, ports with leading zeros cannot bypass SSH.
func endpoint(host, port string) (string, error) {
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || len(host) == 0 || len(host) > 254 {
		return "", errAddress
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", errAddress
		}
		host = ip.Unmap().String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		if len(host) == 0 || len(host) > 253 {
			return "", errAddress
		}
		for part := range strings.SplitSeq(host, ".") {
			if len(part) == 0 || len(part) > 63 {
				return "", errAddress
			}
			for i := 0; i < len(part); i++ {
				b := part[i]
				if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
					return "", errAddress
				}
			}
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(int(n))), nil
}

var errAddress = errors.New("目标地址无效")

type attempt struct {
	from                  origin
	s                     *Server
	cfg                   *Config
	network, address, key string
	// direct receives literal IP targets only. The proxy receives the hostname
	// so its independent resolver can recover from a failed public DNS query.
	targets                                     []string
	local, cached, trial, attempted, directOnly bool
	systemExit                                  bool
	dialed, synthetic                           bool
	skipSuccess                                 bool
	ids                                         []string
	pos                                         int
	deadline, timeStarted                       time.Time
	node                                        string
	parent                                      context.Context
}

// Protected reports whether the literal hostname, address or port must be
// direct. This is lookup-free for previews; live routes also check all
// addresses returned by the local resolver before consulting any nodes.
// Invalid destinations are never eligible to be submitted to a proxy.
func Protected(address string) bool {
	h, p, err := net.SplitHostPort(address)
	if err != nil {
		return true
	}
	canonical, e := endpoint(h, p)
	if e != nil {
		return true
	}
	h, p, _ = net.SplitHostPort(canonical)
	if ip, e := netip.ParseAddr(h); e == nil {
		return p == "22" || protectedIP(ip)
	}
	return p == "22" || protectedName(h)
}

func (s *Server) plan(ctx context.Context, network, address string) *attempt {
	cfg := s.config.Load()
	h, p, _ := net.SplitHostPort(address)
	r := &attempt{
		s: s, cfg: cfg, parent: ctx, network: network, address: address, key: network + "\x00" + address,
		deadline: time.Now().Add(cfg.Timeout),
	}
	r.local = p == "22"
	if ip, err := netip.ParseAddr(h); err == nil {
		r.local = r.local || protectedIP(ip)
		if !s.self(ip, p) {
			r.targets = []string{address}
		}
	} else {
		r.local = r.local || protectedName(h)
		// A local Mihomo resolver can substitute a synthetic address for a
		// public name. It is neither a direct target nor evidence of a LAN
		// destination. Keep the original name for the selected outbound.
		// Protected names, SSH and direct-only mode retain OS resolution.
		skipFake := !r.local && cfg.Mode != "direct"
		lookup, cancel := context.WithDeadline(ctx, r.deadline)
		ips, _ := s.lookup(lookup, "ip", h)
		cancel()
		for _, raw := range ips {
			ip, ok := netip.AddrFromSlice(raw)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			if skipFake && fakeIP.Contains(ip) {
				r.synthetic = true
				continue
			}
			r.local = r.local || protectedIP(ip)
			if !s.self(ip, p) {
				r.targets = append(r.targets, net.JoinHostPort(ip.String(), p))
			}
		}
	}
	r.directOnly = r.local || cfg.Mode == "direct"
	if !r.directOnly && cfg.Mode == "auto" {
		existing := s.route(r.key)
		r.trial = existing.retry
		r.cached = existing.until != 0 && !existing.retry
	}
	return r
}

// useSystemExit is evaluated only after the connection origin is known. A
// local public request follows the selected Tailscale exit node directly;
// forwarded Tailnet traffic and protected targets keep their existing path.
func (r *attempt) useSystemExit() bool {
	return r.cfg.FollowExit && r.cfg.Mode == "auto" && !r.local && !r.from.tailnet &&
		r.cfg == r.s.config.Load() && r.cfg.ExitActive != nil && r.cfg.ExitActive()
}
func (s *Server) self(ip netip.Addr, p string) bool {
	return (ip.IsLoopback() || ip.IsUnspecified()) && s.listener != nil && p == strconv.Itoa(s.Port())
}
func (r *attempt) report(ok bool, reason string) {
	if r.cfg.Report != nil && r.parent.Err() == nil {
		source := "local"
		if r.from.tailnet {
			source = "tailscale"
		}
		r.cfg.Report(Event{Source: source, Device: r.from.device, Network: r.network, Address: r.address, Node: r.node, OK: ok, SystemExit: r.systemExit, Reason: reason, Duration: time.Since(r.timeStarted)})
	}
}
func (r *attempt) dialDirect() net.Conn {
	r.attempted = true
	r.node = ""
	r.timeStarted = time.Now()
	if len(r.targets) == 0 && r.synthetic && r.cfg.RealDNS && r.cfg.Mode == "auto" && !r.systemExit && !r.local && !r.from.tailnet && r.cfg == r.s.config.Load() {
		host, port, _ := net.SplitHostPort(r.address)
		// Reserve part of the original direct budget for the actual dial.
		ctx, cancel := context.WithTimeout(r.parent, time.Until(r.deadline)*2/3)
		ips := r.s.publicDNS.resolve(ctx, host)
		cancel()
		for _, ip := range ips {
			if protectedIP(ip) {
				r.targets = nil
				break
			}
			r.targets = append(r.targets, net.JoinHostPort(ip.String(), port))
		}
	}
	for i, a := range r.targets {
		budget := time.Until(r.deadline)
		if budget <= 0 {
			break
		}
		if i+1 < len(r.targets) {
			budget = max(budget/2, min(budget, 250*time.Millisecond))
		}
		ctx, cancel := context.WithTimeout(r.parent, budget)
		r.dialed = true
		c, err := r.s.direct(ctx, r.network, a)
		cancel()
		if err == nil {
			return c
		}
	}
	return nil
}

// next is used only before relaying any application payload (or after a
// single validated, unanswered TLS ClientHello). A proxy-only route never
// silently falls through to direct for a public destination.
func (r *attempt) next() net.Conn {
	// SNI might replace a public IP with a name that resolves to a local
	// service. A forwarded connection must not become a private dial.
	if r.from.tailnet && r.local {
		r.timeStarted = time.Now()
		r.report(false, "出口不转发内网或管理目标")
		return nil
	}
	if r.useSystemExit() {
		r.systemExit, r.directOnly = true, true
		r.cached, r.trial = false, false
	}
	if !r.attempted && (r.directOnly || r.cfg.Mode == "auto" && !r.cached && !r.trial) {
		if c := r.dialDirect(); c != nil {
			return c
		}
		if r.directOnly {
			switch {
			case r.systemExit && len(r.targets) == 0:
				r.report(false, "Tailscale 出口未取得真实直连地址，未回退本机节点")
			case r.dialed:
				if r.systemExit {
					r.report(false, "Tailscale 出口直连失败，未回退本机节点")
				} else {
					r.report(false, "直连失败")
				}
			case len(r.targets) == 0:
				r.report(false, "没有可用的直连地址，未拨号")
			default:
				r.report(false, "直连预算已用尽，未拨号")
			}
			return nil
		}
	}
	if r.directOnly {
		return nil
	}
	if r.ids == nil && r.cfg.Candidates != nil && r.cfg.Dial != nil {
		r.ids = r.cfg.Candidates(r.network, r.address)
		r.deadline = time.Now().Add(max(12*time.Second, 2*r.cfg.Timeout))
	}
	for r.pos < len(r.ids) && r.pos < 12 && r.parent.Err() == nil && time.Now().Before(r.deadline) {
		id := r.ids[r.pos]
		r.pos++
		if id == "" {
			continue
		}
		r.timeStarted = time.Now()
		r.node = id
		ctx, cancel := context.WithTimeout(r.parent, min(time.Until(r.deadline), max(3*time.Second, r.cfg.Timeout)))
		c, err := r.cfg.Dial(ctx, r.network, id, r.address)
		cancel()
		if err == nil {
			return c
		}
		r.report(false, "节点建连失败")
	}
	if !r.attempted && (r.cached || r.trial) && r.parent.Err() == nil {
		// The old working route disappeared. Don't block direct recovery until
		// the original expiry when every candidate is currently unavailable.
		r.s.remember(r.cfg, r.key, 0, false)
		r.deadline = time.Now().Add(r.cfg.Timeout)
		if c := r.dialDirect(); c != nil {
			return c
		}
	}
	if r.pos == 0 {
		r.timeStarted = time.Now()
		r.report(false, "没有可用的代理节点")
	}
	return nil
}
func (r *attempt) success() {
	switch {
	case r.node == "":
		if r.systemExit {
			r.report(true, "使用 Tailscale 出口直连")
		} else if r.local {
			r.report(true, "内网或管理目标直连")
		} else {
			r.report(true, "直连成功")
		}
	case r.cfg.Mode == "proxy":
		r.report(true, "使用指定代理线路")
	case r.cached:
		r.report(true, "命中近期成功的代理线路")
	case !r.dialed && !r.trial:
		reason := "没有可用的直连地址，已使用代理"
		if len(r.targets) > 0 {
			reason = "直连预算已用尽，未拨号，已使用代理"
		} else if r.synthetic {
			reason = "仅获得虚拟地址，未直连，已使用代理"
		}
		r.report(true, reason)
	default:
		// Never renew on a hit. Once the TTL expires the next session must try
		// direct, even for extremely busy destinations.
		r.s.remember(r.cfg, r.key, r.cfg.TTL, false)
		r.report(true, "直连失败，代理回退成功")
	}
}
