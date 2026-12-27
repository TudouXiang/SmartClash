// Package runner hosts an independent Mihomo process. It never reloads the
// user's current profile, opens a public listener or changes routing or DNS.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Node.Proxy must come from the validated subscription parser. Whole client
// profiles, proxy groups, provider URLs and user rules are never imported.
type Node struct {
	ID    string
	Proxy map[string]any
}

type Core struct {
	ingress, endpoint, secret string
	users                     map[string][16]byte
	http                      *http.Client
	once                      sync.Once
	stop, done                chan struct{}
}

var (
	validID  = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,150}$`)
	errNode  = errors.New("线路已失效或内核未启动")
	errBoot  = errors.New("隔离内核启动失败，请检查节点配置及 Mihomo 版本")
	errDelay = errors.New("节点测速失败")
)

var binaryCache struct {
	sync.Mutex
	override, path, found string
	until                 time.Time
}

// Binary resolves only host-side configuration. A bad explicit override
// stays an error rather than silently launching a different binary.
func Binary() string {
	// PATH discovery may stat hundreds of candidates on Windows. The dashboard
	// reads this value often, including when no core has been installed yet.
	override, path := os.Getenv("SMARTCLASH_MIHOMO"), os.Getenv("PATH")
	b := &binaryCache
	b.Lock()
	defer b.Unlock()
	if b.override != override || b.path != path || !time.Now().Before(b.until) {
		b.found = findBinary(override)
		b.override, b.path = override, path
		b.until = time.Now().Add(time.Minute)
	}
	return b.found
}

func findBinary(custom string) string {
	lookup := func(p string) string {
		if file, err := exec.LookPath(p); err == nil && filepath.IsAbs(file) {
			return file
		}
		return ""
	}
	if custom != "" {
		return lookup(custom)
	}
	var paths []string
	if exe, err := os.Executable(); err == nil {
		paths = append(paths, filepath.Join(filepath.Dir(exe), "mihomo"))
	}
	paths = append(paths, "mihomo", "verge-mihomo")
	paths = append(paths, platformPaths()...)
	for _, p := range paths {
		if file := lookup(p); file != "" {
			return file
		}
	}
	return ""
}

type ingressUser struct {
	Username string `json:"username"`
	UUID     string `json:"uuid"`
}

func uuidText(key [16]byte) string {
	var b [36]byte
	hex.Encode(b[:8], key[:4])
	hex.Encode(b[9:13], key[4:6])
	hex.Encode(b[14:18], key[6:8])
	hex.Encode(b[19:23], key[8:10])
	hex.Encode(b[24:], key[10:])
	b[8], b[13], b[18], b[23] = '-', '-', '-', '-'
	return string(b[:])
}

func (c *Core) config(nodes []Node, port int) ([]byte, error) {
	users := make([]ingressUser, 0, len(nodes))
	keys := make([]byte, 16*len(nodes))
	defer clear(keys)
	rand.Read(keys)
	proxies := make([]map[string]any, 0, len(nodes))
	rules := make([]string, 0, len(nodes)+1)
	for i, n := range nodes {
		if _, seen := c.users[n.ID]; seen || !validID.MatchString(n.ID) || n.Proxy == nil {
			return nil, errors.New("节点标识冲突或参数缺失")
		}
		key := [16]byte(keys[i*16:])
		key[6] = key[6]&15 | 64
		key[8] = key[8]&63 | 128
		c.users[n.ID] = key
		name := "sc-" + n.ID
		users = append(users, ingressUser{Username: name, UUID: uuidText(key)})
		proxy := maps.Clone(n.Proxy)
		proxy["name"] = name
		proxies = append(proxies, proxy)
		rules = append(rules, "IN-USER,"+name+","+name)
	}
	// Use an authenticated, framed local stream for both TCP and UDP. SOCKS
	// UDP loses the authenticated user and would require a listener per node.
	// allow-insecure applies only to this private loopback hop, never egress.
	cfg := map[string]any{
		"mode": "rule", "log-level": "silent", "find-process-mode": "off",
		"ipv6": true, "allow-lan": false, "bind-address": "127.0.0.1",
		"dns": map[string]bool{"enable": false}, "tun": map[string]bool{"enable": false},
		"profile": map[string]bool{"store-selected": false, "store-fake-ip": false},
		"listeners": []map[string]any{{
			"name": "smartclash", "type": "vless", "listen": "127.0.0.1",
			"port": port, "users": users, "allow-insecure": true,
		}},
		"proxies": proxies, "rules": append(rules, "MATCH,REJECT"),
		"external-controller": c.endpoint, "secret": c.secret,
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, errBoot
	}
	return data, nil
}

func reserve() (net.Listener, error) {
	return net.Listen("tcp4", "127.0.0.1:0")
}

// Start uses ctx for startup only. Close must be called even if the caller
// cancels its context after Start returns. Profiles go through an anonymous
// pipe, not process arguments or temporary files.
func Start(ctx context.Context, dir string, nodes []Node) (*Core, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, errors.New("请先添加可用节点")
	}
	exe := Binary()
	if exe == "" {
		return nil, errors.New("未找到 Mihomo，可在程序目录放置内核或设置 SMARTCLASH_MIHOMO")
	}
	if dir != "" {
		var err error
		if dir, err = filepath.Abs(dir); err != nil || os.MkdirAll(dir, 0700) != nil {
			return nil, errBoot
		}
	}
	in, err := reserve()
	if err != nil {
		return nil, errBoot
	}
	defer in.Close()
	controller, err := reserve()
	if err != nil {
		return nil, errBoot
	}
	defer controller.Close()
	c := &Core{
		ingress: in.Addr().String(), endpoint: controller.Addr().String(), secret: rand.Text(),
		users: make(map[string][16]byte, len(nodes)), stop: make(chan struct{}), done: make(chan struct{}),
		http: &http.Client{Transport: &http.Transport{
			MaxConnsPerHost: 8, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
		}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	data, err := c.config(nodes, in.Addr().(*net.TCPAddr).Port)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(dir, "sc-core-")
	if err != nil {
		return nil, errBoot
	}
	read, write, err := os.Pipe()
	if err != nil {
		os.Remove(work)
		return nil, errBoot
	}
	in.Close()
	controller.Close()
	go func() {
		defer close(c.done)
		defer os.RemoveAll(work)
		defer c.http.CloseIdleConnections()
		supervise(exe, work, read, c.stop)
	}()
	go func() {
		defer write.Close()
		defer clear(data)
		write.Write(data)
	}()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-wait.Done():
			c.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errBoot
		case <-c.done:
			return nil, errBoot
		case <-ticker.C:
			if c.ready(wait) && wait.Err() == nil && c.Alive() {
				return c, nil
			}
		}
	}
}

func (c *Core) Alive() bool {
	if c == nil {
		return false
	}
	select {
	case <-c.done:
		return false
	case <-c.stop:
		return false
	default:
		return true
	}
}

func (c *Core) Close() {
	if c == nil {
		return
	}
	c.once.Do(func() { close(c.stop) })
	<-c.done
}

func (c *Core) get(ctx context.Context, path string, v any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+c.endpoint+path, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	res, err := c.http.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(v) == nil
}

func (c *Core) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var v struct{ Version string }
	if !c.get(ctx, "/version", &v) || v.Version == "" {
		return false
	}
	// Controller readiness alone does not mean a custom listener bound.
	conn, err := new(net.Dialer).DialContext(ctx, "tcp4", c.ingress)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Delay accepts an operator-selected, trusted target, not arbitrary browser
// input. No controller or subscription credentials are sent to that target.
func (c *Core) Delay(ctx context.Context, id, targetURL string) (time.Duration, error) {
	if !c.Alive() {
		return 0, errNode
	}
	if _, ok := c.users[id]; !ok {
		return 0, errNode
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || strings.ContainsAny(targetURL, "\r\n") {
		return 0, errDelay
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	timeout := max(1, min(5000, time.Until(deadline).Milliseconds()))
	q := url.Values{"url": {targetURL}, "timeout": {strconv.FormatInt(timeout, 10)}, "expected": {"200-399/401"}}
	var reply struct{ Delay *uint16 }
	if !c.get(ctx, "/proxies/sc-"+id+"/delay?"+q.Encode(), &reply) || reply.Delay == nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errDelay
	}
	return time.Duration(max(*reply.Delay, 1)) * time.Millisecond, nil
}
