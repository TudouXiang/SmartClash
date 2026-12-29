package smartclash

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDNSDraftIsAtomicAndSeparate(t *testing.T) {
	const url = "?dnsPlan=1"
	dir := apiTempDir(t)
	s := apiOpen(t, dir)
	var d dnsDraft
	apiRequest(t, s, "GET", url, nil, 200, &d)
	if d.Revision != "initial" || d.Policy.Version != 1 || len(d.Policy.Gateway)+len(d.Policy.Private) != 0 {
		t.Fatal(d)
	}
	original := s.live.Load()
	d.Policy.Gateway = []string{"GITHUB.com.", "Docker.io"}
	d.Policy.Private = []string{"corp.example"}
	var fresh dnsDraft
	apiRequest(t, s, "POST", url, d, 200, &fresh)
	if fresh.Revision == d.Revision || strings.Join(fresh.Policy.Gateway, ",") != "docker.io,github.com" || original != s.live.Load() {
		t.Fatal("save reset the proxy or did not normalize rules")
	}
	apiRequest(t, s, "POST", url, d, 409, nil)
	var same dnsDraft
	apiRequest(t, s, "POST", url, fresh, 200, &same)
	if fresh.Revision != same.Revision {
		t.Fatal("unnecessary rewrite")
	}
	other := apiOpen(t, dir)
	apiRequest(t, other, "GET", url, nil, 200, &same)
	if same.Revision != fresh.Revision || same.Policy.Private[0] != "corp.example" {
		t.Fatal("lost policies after restart")
	}
	for _, q := range []string{"", "?live=1", "?live=1&scope=trace&delta=1"} {
		var reply map[string]any
		apiRequest(t, s, "GET", q, nil, 200, &reply)
		b, _ := json.Marshal(reply)
		if bytes.Contains(b, []byte("corp.example")) || bytes.Contains(b, []byte("gatewayDomains")) {
			t.Fatal("sensitive suffix leaked into live updates")
		}
	}
	file := filepath.Join(dir, "dns-plan.json")
	if err := os.WriteFile(file, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	apiRequest(t, s, "POST", url, fresh, 500, nil)
	if raw, _ := os.ReadFile(file); string(raw) != "corrupt" {
		t.Fatal("overwritten on read failure")
	}
}
func TestDNSDraftBoundaries(t *testing.T) {
	const url = "?dnsPlan=1"
	s := apiOpen(t, apiTempDir(t))
	for _, host := range []string{"ts.net", "bad.onion", "bad.corp", "foo.tailscale.io", "foo.test", "foo.arpa", " foo.net", "DEV.TS.NET.", "x.tailscale.com", "gateway.lan", "private.local", "localhost", "bad..host.org", "192.0.2.1", "::1", "[::1]", "*.example.org", "https://example.org", "corp.example:9999", "alias.corp.example", "example.org/xyz", "abc?token=abc", "-bad.xyz", "foo.123"} {
		t.Run(host, func(t *testing.T) {
			apiRequest(t, s, "POST", url, dnsDraft{"initial", dnsPolicy{1, []string{host}, []string{"corp.example"}}}, 400, nil)
		})
	}
	for _, bad := range []string{`{}`, `{"revision":"x","policy":{"version":2,"privateDomains":[],"gatewayDomains":[]}}`, `{"revision":"x","policy":{"version":1,"privateDomains":[],"gatewayDomains":[],"token":"forbidden"}}`, `{"revision":"x","policy":{"version":1,"privateDomains":[],"gatewayDomains":[]}}{}`, strings.Repeat(" ", maxPolicyBytes+4) + "{}"} {
		apiRequest(t, s, "POST", url, bad, 400, nil)
	}
	apiRequest(t, s, "GET", url+"&dnsPlan=1", nil, 400, nil)
	apiRequest(t, s, "PUT", url, nil, 405, nil)
	apiRequest(t, s, "POST", url, dnsDraft{"initial", dnsPolicy{1, make([]string, 129), []string{}}}, 400, nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/smartclash"+url, nil))
	if !strings.Contains(w.Body.String(), "ts.net") || w.Code != 200 {
		t.Fatal("protected suffixes missing")
	}
}
