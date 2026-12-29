package smartclash

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// This document is an offline input for the gateway compiler. Editing it
// never reconfigures the running listener, OS DNS or the user's routing.
type dnsPolicy struct {
	Version int      `json:"version"`
	Gateway []string `json:"gatewayDomains"`
	Private []string `json:"privateDomains"`
}
type dnsDraft struct {
	Revision string    `json:"revision"`
	Policy   dnsPolicy `json:"policy"`
}

const maxPolicyBytes = 64 << 10

var protectedSuffixes = []string{
	"localhost", "local", "localdomain", "lan", "home", "home.arpa", "internal", "intranet", "corp", "private",
	"invalid", "test", "example", "onion", "arpa", "ts.net", "tailscale.net", "tailscale", "tailscale.io", "tailscale.com",
}

func suffixOf(host, suffix string) bool { return host == suffix || strings.HasSuffix(host, "."+suffix) }

func (p *dnsPolicy) validate() error {
	if p.Version != 1 || p.Gateway == nil || p.Private == nil || len(p.Gateway)+len(p.Private) > 128 {
		return errors.New("请使用版本 1 的分流清单，最多 128 个域名")
	}
	seen := map[string]bool{}
	for i, domains := range [][]string{p.Gateway, p.Private} {
		for j, raw := range domains {
			host := strings.TrimSuffix(strings.ToLower(raw), ".")
			last := host[strings.LastIndexByte(host, '.')+1:]
			if !validHost(host) || !strings.Contains(host, ".") || net.ParseIP(host) != nil || strings.Trim(last, "0123456789") == "" {
				return errors.New("请输入完整域名，不能包含路径、IP、端口或通配符")
			}
			if i == 0 {
				for _, s := range protectedSuffixes {
					if suffixOf(host, s) || suffixOf(s, host) {
						return errors.New("内网或管理域名不能交给公网网关")
					}
				}
			}
			if seen[host] {
				return errors.New("域名重复，请检查两份清单")
			}
			domains[j] = host
			seen[host] = true
		}
		slices.Sort(domains)
	}
	for host := range seen {
		for _, suffix, ok := strings.Cut(host, "."); ok; _, suffix, ok = strings.Cut(suffix, ".") {
			if seen[suffix] {
				return errors.New("域名和它的子域名不能同时出现在清单中")
			}
		}
	}
	return nil
}

func readDraft(r io.Reader) (dnsDraft, error) {
	var d dnsDraft
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(&struct{}{}) != io.EOF || d.Revision == "" {
		return d, errors.New("无法读取分流清单，请检查文件格式和版本")
	}
	err := d.Policy.validate()
	return d, err
}
func loadDraft(path string) (dnsDraft, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return dnsDraft{"initial", dnsPolicy{1, []string{}, []string{}}}, nil
	}
	if err != nil {
		return dnsDraft{}, err
	}
	defer f.Close()
	if info, e := f.Stat(); e != nil || !info.Mode().IsRegular() || info.Size() > maxPolicyBytes {
		return dnsDraft{}, errors.New("invalid draft")
	}
	return readDraft(f)
}

// The normal SmartClash API and the local session relay enforce the same
// access controls for the draft. No private suffixes appear in live polls.
func (s *Service) serveDNSPlan(w http.ResponseWriter, r *http.Request) bool {
	if !strings.Contains(r.URL.RawQuery, "dnsPlan") {
		return false
	}
	if r.URL.RawQuery != "dnsPlan=1" {
		if !r.URL.Query().Has("dnsPlan") {
			return false
		}
		http.Error(w, "无效的分流请求", 400)
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "请求方法不支持", 405)
		return true
	}
	var next dnsDraft
	if r.Method == http.MethodPost {
		var err error
		next, err = readDraft(http.MaxBytesReader(w, r.Body, maxPolicyBytes))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return true
		}
	}
	path := filepath.Join(s.dir, "dns-plan.json")
	// Serialise only the revision check and atomic write. GET reads a complete
	// file even while a new revision is being published.
	if r.Method == http.MethodPost {
		if !s.tx.TryLock() {
			http.Error(w, "其他设置正在保存，请稍后重试", 409)
			return true
		}
		defer s.tx.Unlock()
		if s.ctx.Err() != nil || s.broken {
			http.Error(w, "当前服务只读", 409)
			return true
		}
	}
	current, err := loadDraft(path)
	if err != nil {
		http.Error(w, "无法读取原分流清单，已保留磁盘文件", 500)
		return true
	}
	if r.Method == http.MethodPost {
		if next.Revision != current.Revision {
			http.Error(w, "清单已在另一窗口修改，请刷新后再编辑", 409)
			return true
		}
		if !slices.Equal(next.Policy.Gateway, current.Policy.Gateway) || !slices.Equal(next.Policy.Private, current.Policy.Private) {
			next.Revision = rand.Text()
			if err := persist(path, next); err != nil {
				http.Error(w, err.Error(), 500)
				return true
			}
			current = next
		}
	}
	_ = json.NewEncoder(w).Encode(struct {
		dnsDraft
		Protected []string `json:"protected"`
	}{current, protectedSuffixes})
	return true
}
