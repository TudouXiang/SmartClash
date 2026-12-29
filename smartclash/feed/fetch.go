// Package feed imports subscription data without trusting supplied core settings.
package feed

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Node contains the private proxy definition. Only public metadata should be
// projected into a browser response, never the Proxy map or a subscription URL.
type Node struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Source string         `json:"source"`
	Region string         `json:"region"`
	City   string         `json:"city"`
	Type   string         `json:"type"`
	UDP    bool           `json:"udp"`
	Rate   float64        `json:"rate"`
	Proxy  map[string]any `json:"proxy"`
}

// Debugging a subscription must not dump credentials. Persistence uses JSON
// while browser handlers project only public metadata.
func (n Node) String() string   { return "node " + n.ID }
func (n Node) GoString() string { return n.String() }

type Quota struct {
	Used   int64 `json:"used"`
	Total  int64 `json:"total"`
	Expire int64 `json:"expire"`
}

const MaxBytes = 4 << 20
const MaxNodes = 4096
const automaticRefreshSeconds int64 = 21600

var (
	errAddress = errors.New("请使用公网 HTTPS 订阅地址，不支持本机、内网或保留地址")
	errFetch   = errors.New("订阅下载失败，请检查网址或网络")
	errPrivate = errors.New("订阅域名指向内网或保留地址，已阻止连接")
	errDNS     = errors.New("未能解析订阅域名，请检查 DNS 和网络连接")
	errFakeIP  = errors.New("检测到代理 Fake-IP，无法获取已验证的公网地址，请检查加密 DNS 或粘贴订阅内容")
	errTLS     = errors.New("订阅服务器证书验证失败，请检查域名、系统时间或证书")
	errConnect = errors.New("无法连接订阅服务器，请检查网络或稍后重试")
	errTimeout = errors.New("订阅下载超时，请稍后重试")
	errSize    = errors.New("订阅过大，最多 4 MiB、4096 条节点")
	errEmpty   = errors.New("没有找到支持的有效节点，请确认订阅格式或套餐是否过期")
)

// Exclude non-public address space, including CGNAT (used by Tailscale),
// documentation/benchmark ranges and IPv4 transition mechanisms.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	fakeRange,
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" ||
		ip.Is6() && ip.As16()[0]>>5 != 1 {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func publicHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicIP(ip)
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, s := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".ts.net", ".onion"} {
		if strings.HasSuffix(host, s) {
			return false
		}
	}
	for _, part := range strings.Split(host, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for i := range len(part) {
			c := part[i]
			if c != '-' && !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') {
				return false
			}
		}
	}
	_, err := strconv.ParseUint(host[strings.LastIndexByte(host, '.')+1:], 10, 64)
	return err != nil
}

// ValidateURL does not perform DNS lookups. The transport must additionally
// validate and pin the exact IP for every new connection and redirect.
func ValidateURL(raw string) error {
	if len(raw) > 8192 || strings.ContainsAny(raw, "\\\r\n\t ") {
		return errAddress
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !publicHost(u.Hostname()) || strings.HasSuffix(u.Host, ":") {
		return errAddress
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return errAddress
		}
	}
	return nil
}

var subscriptionHTTP = &http.Transport{
	DialTLSContext:         dialSubscriptionTLS,
	ResponseHeaderTimeout:  12 * time.Second,
	MaxResponseHeaderBytes: 64 << 10,
	DisableKeepAlives:      true,
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 4 || ValidateURL(req.URL.String()) != nil {
		return errAddress
	}
	req.Header.Del("Referer")
	// A subscription validator belongs to the original URL. Go copies request
	// headers on redirect, so remove them before the redirected request is sent.
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Modified-Since")
	return nil
}

func Fetch(ctx context.Context, rawURL, source string) ([]Node, Quota, error) {
	result, err := FetchConditional(ctx, rawURL, source, Conditional{})
	return result.Nodes, result.Quota, err
}

// Conditional carries only a same-URL validator. Callers persist validators
// separately from browser projections. A redirect never receives them.
type Conditional struct {
	URLHash, ETag, Modified string
}

// Result includes a bounded wait hint. Automatic refreshes never run more
// often than the historical six-hour cadence. Validators stay on the host.
type Result struct {
	Nodes       []Node
	Quota       Quota
	NotModified bool
	ETag        string
	Modified    string
	NextCheck   int64
}

func URLKey(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%x", h[:16])
}

func FetchConditional(ctx context.Context, rawURL, source string, prior Conditional) (Result, error) {
	return fetchConditional(ctx, rawURL, source, prior, subscriptionHTTP, time.Now())
}

func validETag(s string) bool {
	if !validHeaderValue(s, 256) {
		return false
	}
	tag := strings.TrimPrefix(s, "W/")
	return len(tag) >= 2 && tag[0] == '"' && tag[len(tag)-1] == '"' && !strings.ContainsAny(tag[1:len(tag)-1], `" `)
}

func validModified(s string) bool {
	if !validHeaderValue(s, 64) {
		return false
	}
	_, err := http.ParseTime(s)
	return err == nil
}

func validHeaderValue(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit || strings.TrimSpace(s) != s {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func delaySeconds(value string, now time.Time) int64 {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 64 {
		return 0
	}
	if t, err := http.ParseTime(value); err == nil {
		return max(0, min(86400, t.Unix()-now.Unix()))
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return max(0, min(86400, n))
}

// Providers sometimes return an HTML page containing an account-specific
// explanation. Read a bounded prefix and return only fixed, local messages.
func subscriptionStatus(resp *http.Response) error {
	status := resp.StatusCode
	if status == 401 || status == 403 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		page := strings.ToLower(string(raw))
		for _, hint := range []string{"token is error", "invalid token", "token is invalid", "token expired", "token has expired", "订阅令牌无效", "订阅链接已失效"} {
			if strings.Contains(page, hint) {
				return fmt.Errorf("订阅令牌无效或已过期（HTTP %d），请从服务商重新复制订阅链接", status)
			}
		}
		return fmt.Errorf("服务商拒绝访问（HTTP %d），请核对订阅地址和套餐状态", status)
	}
	if status == 429 {
		return errors.New("订阅请求过于频繁（HTTP 429），请稍后重试")
	}
	return fmt.Errorf("订阅服务返回 HTTP %d", status)
}

func fetch(ctx context.Context, rawURL, source string, transport http.RoundTripper) ([]Node, Quota, error) {
	result, err := fetchConditional(ctx, rawURL, source, Conditional{}, transport, time.Now())
	return result.Nodes, result.Quota, err
}

func fetchConditional(ctx context.Context, rawURL, source string, prior Conditional, transport http.RoundTripper, now time.Time) (Result, error) {
	if ValidateURL(rawURL) != nil {
		return Result{}, errAddress
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Result{}, errAddress
	}
	originalURL := req.URL.String()
	req.Header.Set("User-Agent", "Clash.Meta/1.19 SmartClash")
	key := URLKey(rawURL)
	sentConditional := false
	if prior.URLHash == key {
		if validETag(prior.ETag) {
			req.Header.Set("If-None-Match", prior.ETag)
			sentConditional = true
		}
		if validModified(prior.Modified) {
			req.Header.Set("If-Modified-Since", prior.Modified)
			sentConditional = true
		}
	}
	redirected := false
	client := http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		redirected = true
		return checkRedirect(next, via)
	}}
	resp, err := client.Do(req)
	if err != nil {
		// url.Error embeds query credentials. Never send it to the UI or logs.
		for _, reason := range []error{errAddress, errPrivate, errDNS, errFakeIP, errTLS, errConnect, errTimeout} {
			if errors.Is(err, reason) {
				return Result{}, reason
			}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return Result{}, errTimeout
		}
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, errFetch
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.StatusCode == http.StatusNotModified {
		// A validator is only meaningful for the original request, not a
		// redirect target. Reject unsolicited 304s and changed origins too.
		if redirected || !sentConditional || resp.Request == nil || resp.Request.URL == nil || resp.Request.URL.String() != originalURL {
			return Result{}, errFetch
		}
		result := Result{NotModified: true, ETag: prior.ETag, Modified: prior.Modified, NextCheck: automaticRefreshSeconds}
		if validETag(resp.Header.Get("ETag")) {
			result.ETag = resp.Header.Get("ETag")
		}
		if modified := resp.Header.Get("Last-Modified"); validModified(modified) {
			result.Modified = modified
		}
		if seconds := delaySeconds(resp.Header.Get("Retry-After"), now); seconds > 0 {
			result.NextCheck = max(automaticRefreshSeconds, seconds)
		}
		return result, nil
	}
	if resp.Body == nil {
		return Result{}, errFetch
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, subscriptionStatus(resp)
	}
	if resp.ContentLength > MaxBytes {
		return Result{}, errSize
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return Result{}, errFetch
	}
	nodes, err := Parse(data, source)
	if err != nil {
		return Result{}, err
	}
	// Some providers include a complete account URL or access key in a
	// decorative node label. Don't project a reflected token to the UI.
	urls := []*url.URL{req.URL}
	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL != req.URL {
		urls = append(urls, resp.Request.URL)
	}
	for _, u := range urls {
		var credentials []string
		for _, values := range u.Query() {
			for _, v := range values {
				if len(v) >= 6 {
					credentials = append(credentials, v)
				}
			}
		}
		for part := range strings.SplitSeq(u.Path, "/") {
			if len(part) >= 12 {
				credentials = append(credentials, part)
			}
		}
		for i := range nodes {
			for _, key := range credentials {
				if strings.Contains(nodes[i].Name, key) {
					nodes[i].Name = "节点 " + nodes[i].ID[:6]
					nodes[i].Proxy["name"] = nodes[i].Name
					break
				}
			}
		}
	}
	result := Result{Nodes: nodes, Quota: parseQuota(resp.Header.Get("Subscription-Userinfo")), NextCheck: automaticRefreshSeconds}
	// Only retain validators from the original resource. A CDN or mirror
	// reached by redirect may use a different validator namespace, so sending
	// its response validators back to the original URL could cause false 304s.
	if !redirected && (resp.Request == nil || resp.Request.URL == nil || resp.Request.URL.String() == originalURL) {
		if validETag(resp.Header.Get("ETag")) {
			result.ETag = resp.Header.Get("ETag")
		}
		if modified := resp.Header.Get("Last-Modified"); validModified(modified) {
			result.Modified = modified
		}
	}
	return result, nil
}

func parseQuota(s string) Quota {
	var q Quota
	var up, down int64
	for item := range strings.SplitSeq(s, ";") {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "upload":
			up = n
		case "download":
			down = n
		case "total":
			q.Total = n
		case "expire":
			q.Expire = n
		}
	}
	if up <= math.MaxInt64-down {
		q.Used = up + down
	}
	return q
}
