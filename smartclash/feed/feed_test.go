package feed

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"smartclash.app/smartclash/runner"
)

const sample = `mixed-port: 1
external-controller: 0.0.0.0:9090
proxies:
  - {name: '🇯🇵 东京 01 0.5x', type: ss, server: jp.example.org, port: 443, cipher: aes-256-gcm, password: 001234, udp: true}
  - {name: 'Japan duplicate', type: ss, server: jp.example.org, port: '443', cipher: aes-256-gcm, password: '001234', udp: true}
  - {name: '🇺🇸 Phoenix 01 2倍', type: trojan, server: us.example.org, port: 443, password: synthetic, sni: www.example.org}
  - {name: '剩余流量 998 GB', type: ss, server: info.example.org, port: 443, cipher: aes-128-gcm, password: info}
  - {name: 'Unsupported node', type: unsupported, server: uk.example.org, port: 443}
`

func TestSourceStability(t *testing.T) {
	list, report, err := ParseWithReport([]byte(sample), "source-a")
	if err != nil || len(list) != 2 || report.Skipped != 2 || report.Duplicate != 1 {
		t.Fatalf("got %d nodes, %+v, %v", len(list), report, err)
	}
	jp, us := list[0], list[1]
	if jp.Source != "source-a" || jp.Region != "日本" || jp.City != "东京" || jp.Rate != 0.5 || !jp.UDP || jp.Proxy["password"] != "001234" || jp.Proxy["port"] != 443 {
		t.Fatalf("invalid JP metadata %+v", jp)
	}
	if us.Region != "美国" || us.City != "凤凰城" || us.Rate != 2 || us.UDP {
		t.Fatalf("invalid US metadata %+v", us)
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]{24}$`).MatchString(jp.ID) {
		t.Fatal("unsafe id")
	}
	rename, err := Parse([]byte(strings.Replace(sample, jp.Name, "another name", 1)), "source-a")
	if err != nil || rename[0].ID != jp.ID {
		t.Fatal("rename lost node identity")
	}
	duplicate, err := Parse([]byte(sample), "source-b")
	if err != nil || duplicate[0].ID == jp.ID {
		t.Fatal("ID collision across subscriptions")
	}
}

func TestRejectCoreOverrides(t *testing.T) {
	doc := `
proxies:
  - name: ok
    type: vless
    uuid: 00000000-0000-4000-8000-000000000001
    server: edge.example.org
    port: 8443
    network: ws
    ws-opts: {path: /ws, headers: {Host: www.example.org, Authorization: dropped}}
    dialer-proxy: dropped
    interface-name: dropped
    private-key: dropped
    certificate: dropped
    reality-custom: dropped
    plugin: dropped
  - {name: nope, type: direct, server: foo.example.org, port: 1080}
  - {name: nope, type: ss, server: foo.example.org, port: 1080, cipher: aes-128-gcm, password: fake, plugin: dropped}
  - {name: nope, type: socks5, server: 127.0.0.1, port: 9999}
  - {name: nope, type: socks5, server: 100.64.4.5, port: 9999}
  - {name: nope, type: socks5, server: 172.31.0.1, port: 9999}
  - {name: nope, type: socks5, server: 192.168.10.5, port: 9999}
  - {name: nope, type: socks5, server: example.org, port: 65536}
rules: [MATCH,DIRECT]
`
	list, err := Parse([]byte(doc), "feed")
	if err != nil || len(list) != 1 {
		t.Fatalf("invalid count %d, %v", len(list), err)
	}
	raw, _ := json.Marshal(list[0].Proxy)
	if strings.Contains(string(raw), "dropped") || !strings.Contains(string(raw), "www.example.org") {
		t.Fatal("unsafe nested settings")
	}
}

func TestNoCertificateOverridesOrCredentialsInLabel(t *testing.T) {
	const malicious = `tls:
  certificate: client.pem
  private-key: private.pem
  custom-certificates:
    - file:///etc/hosts
proxies:
  - name: 'https://nodes.example.org/subscription?token=reflected'
    type: trojan
    server: example.org
    password: hidden
    port: 8443
    skip-cert-verify: true
    private-key: file:///etc/passwd
    certificate: private.pem
    client-fingerprint: /path/to/dropped
    fingerprint: untrusted
    allow-insecure: true
    dialer-proxy: MYSERVICE
    ech-opts: {enable: true, config: synthetic}
  - name: 'Tokyo reflected-123'
    type: ss
    server: example.org
    port: 443
    cipher: aes-256-gcm
    password: reflected-123
    plugin: v2ray-plugin
    plugin-opts: {mode: websocket, tls: true, skip-cert-verify: true, certificate: client.pem}
`
	nodes, err := Parse([]byte(malicious), "test")
	if err != nil || len(nodes) != 2 {
		t.Fatalf("unexpected sanitized list: %v", err)
	}
	for _, node := range nodes {
		if !strings.HasPrefix(node.Name, "节点 ") || node.Proxy["name"] != node.Name {
			t.Fatal("sensitive UI label")
		}
		private, _ := json.Marshal(node.Proxy)
		for _, bad := range []string{"skip-cert", "private-key", "certificate", "fingerprint", "insecure", "MYSERVICE", "ech-opts", "file://"} {
			if strings.Contains(string(private), bad) {
				t.Fatalf("unsupported key %s was forwarded", bad)
			}
		}
		if strings.Contains(fmt.Sprintf("%v %#v %+v", node, node, node), "password") {
			t.Fatal("node formatting returned private fields")
		}
	}
	uri, err := Parse([]byte("trojan://hidden@proxy.example.org:443?allowInsecure=1#Tokyo"), "test")
	if err != nil || uri[0].Proxy["skip-cert-verify"] != nil {
		t.Fatal("URI accepted insecure TLS")
	}
}

func uris() string {
	b64 := func(s string) string { return base64.RawStdEncoding.EncodeToString([]byte(s)) }
	return strings.Join([]string{
		"ss://" + b64("aes-256-gcm:synthetic") + "@jp.example.org:8443#JP01",
		"ss://" + b64("aes-256-gcm:token@hk.example.org:8443") + "#HK01",
		"trojan://synthetic@us.example.org:443?sni=s.example.org#US%20Phoenix",
		"hy2://synthetic@sg.example.org:443#SG",
		"vmess://" + b64(`{"v":"2","ps":"🇯🇵 大阪","add":"jp2.example.org","port":443,"id":"00000000-0000-4000-8000-000000000002","aid":"0","net":"ws","path":"/connect","host":"s.example.org","tls":"tls"}`),
		"vless://00000000-0000-4000-8000-000000000003@eu.example.org:443?security=tls&type=grpc&serviceName=test&sni=www.example.org#Frankfurt",
		"tuic://00000000-0000-4000-8000-000000000004:synthetic@us2.example.org:443?congestion_control=bbr&udp_relay_mode=native#LAX",
		"socks5://alice:synthetic@proxy.example.org:1080#Tokyo",
		"ssr://" + b64("ssr.example.org:8443:auth_aes128_sha1:aes-256-cfb:plain:"+b64("synthetic")+"/?remarks="+b64("HK02")),
	}, "\n")
}

func TestURIs(t *testing.T) {
	for _, data := range []string{uris(), base64.StdEncoding.EncodeToString([]byte(uris())), base64.RawURLEncoding.EncodeToString([]byte(uris()))} {
		list, err := Parse([]byte(data), "feed")
		if err != nil || len(list) != 9 {
			t.Fatalf("got %d, %v", len(list), err)
		}
		if list[0].Region != "日本" || list[1].Region != "香港" || list[2].City != "凤凰城" || list[3].Type != "hysteria2" || list[4].City != "大阪" || list[5].Region != "德国" || list[6].Type != "tuic" || list[7].City != "东京" || list[8].Region != "香港" {
			t.Fatalf("metadata mismatch %+v", list)
		}
		if object(list[5].Proxy, "grpc-opts")["grpc-service-name"] != "test" || object(list[4].Proxy, "ws-opts")["path"] != "/connect" {
			t.Fatal("transport options dropped")
		}
	}
}

func TestOptionalCore(t *testing.T) {
	exe := os.Getenv("SMARTCLASH_TEST_CORE")
	if exe == "1" {
		exe = runner.Binary()
	}
	if exe == "" {
		t.Skip("set SMARTCLASH_TEST_CORE to a local Mihomo to validate the generated proxy maps")
	}
	nodes, err := Parse([]byte(uris()), "feed")
	if err != nil {
		t.Fatal(err)
	}
	proxies := make([]map[string]any, len(nodes))
	for i, node := range nodes {
		proxies[i] = node.Proxy
		proxies[i]["name"] = node.ID
	}
	config, err := json.Marshal(map[string]any{"proxies": proxies, "rules": []string{"MATCH,DIRECT"}})
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	file := filepath.Join(tmp, "config.yaml")
	if err = os.WriteFile(file, config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-d", tmp, "-f", file, "-t")
	cmd.Dir = tmp
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("synthetic core configuration refused: %v %s", err, out)
	}
}

func TestRejectInvalidInputs(t *testing.T) {
	for _, s := range []string{"", "proxies: []", "<html>Example</html>", "proxies: &a [*a]", "proxies: wrong", "--", "vmess://!!!!", "trojan://x@127.0.0.1:8443", "ss://bad", "vless://uuid@local:65535", "proxies: [a: 1, b: 2]", "proxies: [{name: x, type: socks5, server: proxy.example.org, port: 80, port: 80}]"} {
		if _, err := Parse([]byte(s), "source"); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	if _, err := Parse(make([]byte, MaxBytes+1), "source"); !errors.Is(err, errSize) {
		t.Fatal("oversized feed accepted")
	}
	if _, err := Parse([]byte(strings.Repeat("ss://bad\n", MaxNodes+1)), "source"); !errors.Is(err, errSize) {
		t.Fatal("too many accepted")
	}
}

func TestURL(t *testing.T) {
	for _, s := range []string{"http://site.example", "https://localhost", "https://a.local", "https://[::1]", "https://[::ffff:127.0.0.1]", "https://192.168.0.2", "https://[fc00::11]", "https://100.65.0.1", "https://169.254.169.254", "https://127.1", "https://2130706433", "https://user:secret@public.example", "https://public.example:65536", "https://203.0.113.12", "https://a.ts.net", "https://[64:ff9b::7f00:1]"} {
		if ValidateURL(s) == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"https://feeds.example.org/api?key=test", "https://8.8.8.8:4443", "https://[2606:4700:4700::1111]/abc"} {
		if ValidateURL(s) != nil {
			t.Errorf("rejected %q", s)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }
func reply(code int, header http.Header, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func TestFetch(t *testing.T) {
	hits := 0
	f := roundTrip(func(req *http.Request) (*http.Response, error) {
		hits++
		if hits == 1 {
			return reply(302, http.Header{"Location": {"https://cdn.example.org/download"}}, ""), nil
		}
		if req.Header.Get("Referer") != "" {
			t.Error("redirect leaked credentials")
		}
		return reply(200, http.Header{"Subscription-Userinfo": {"upload=100; download=200; total=900; expire=1800000000"}}, sample), nil
	})
	nodes, q, err := fetch(t.Context(), "https://a.example.org/priv?key=never-send-in-referer", "src", f)
	if err != nil || len(nodes) != 2 || q.Used != 300 || q.Total != 900 || q.Expire != 1800000000 || hits != 2 {
		t.Fatalf("bad response %d, %+v, %v", hits, q, err)
	}
}

func TestFetchRedirectAndErrors(t *testing.T) {
	for _, redirect := range []string{"https://127.0.0.1:8080/admin", "http://public.example.org", "https://[::1]/", "https://meta.local/", "https://100.100.100.100/"} {
		hits := 0
		f := roundTrip(func(*http.Request) (*http.Response, error) {
			hits++
			return reply(302, http.Header{"Location": {redirect}}, ""), nil
		})
		_, _, err := fetch(t.Context(), "https://public.example.org/url?token=hidden", "src", f)
		if !errors.Is(err, errAddress) || hits != 1 {
			t.Fatalf("unexpected redirect %d %v", hits, err)
		}
	}
	f := roundTrip(func(req *http.Request) (*http.Response, error) { return nil, errors.New("private upstream error") })
	_, _, err := fetch(context.Background(), "https://public.example.org/url?token=hidden", "src", f)
	if err != errFetch {
		t.Fatal("unexpected disclosure")
	}
}

func TestReflectedAccessKey(t *testing.T) {
	f := roundTrip(func(req *http.Request) (*http.Response, error) {
		return reply(200, http.Header{}, strings.ReplaceAll(sample, "东京 01", "Tokyo reflected-token")), nil
	})
	list, _, err := fetch(t.Context(), "https://public.example.org/sub?token=reflected-token", "a", f)
	if err != nil || len(list) != 2 || strings.Contains(list[0].Name, "reflected-token") {
		t.Fatal("credentials in metadata")
	}
}

func BenchmarkImport(b *testing.B) {
	var lines strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&lines, "trojan://secret-%d@edge.example.org:443?type=ws&path=%%2Fws#%s-%d-1.5x\n", i, []string{"Tokyo", "凤凰城", "🇸🇬", "Germany", "Unknown"}[i%5], i)
	}
	data := []byte(lines.String())
	b.ReportAllocs()
	for b.Loop() {
		list, err := Parse(data, "first")
		if len(list) != 1000 || err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLabels(b *testing.B) {
	for b.Loop() {
		for _, name := range []string{"Tokyo-1.5x", "US Phoenix", "香港 01", "未知", "🇸🇬 #3"} {
			classify(name)
		}
	}
}

func TestSubscriptionStatusMessages(t *testing.T) {
	for _, tc := range []struct {
		code       int
		body, want string
	}{
		{403, "<title>Forbidden</title><p>token is error</p>", "订阅令牌无效"},
		{403, "permission denied", "服务商拒绝访问"},
		{401, "INVALID TOKEN", "订阅令牌无效"},
		{429, "", "过于频繁"},
		{503, "", "HTTP 503"},
	} {
		_, _, err := fetch(t.Context(), "https://public.example.org/sub?token=secret", "src", roundTrip(func(req *http.Request) (*http.Response, error) {
			return reply(tc.code, nil, tc.body+"secret"), nil
		}))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("unexpected message %v", err)
		}
	}
}
