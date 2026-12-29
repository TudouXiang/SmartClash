package smartclash

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"smartclash.app/smartclash/gateway"
	"smartclash.app/smartclash/runner"
	"strconv"
	"strings"
	"time"
)

type command struct {
	Op          string      `json:"op"`
	Revision    string      `json:"revision"`
	ID          string      `json:"id"`
	Data        string      `json:"data"`
	Name        string      `json:"name"`
	Ticket      string      `json:"ticket"`
	Enable      bool        `json:"enable"`
	Minutes     int         `json:"minutes"`
	Preferences Preferences `json:"preferences"`
	Groups      []Group     `json:"groups"`
	Rules       []Rule      `json:"rules"`
}

// Send one short display label to every client. Raw transport errors may
// include private hostnames or proxy parameters, so only use stable codes.
type sampleView struct {
	health
	Failure string `json:"failure,omitempty"`
}

// Explicitly project only public fields. A feed.Node also contains credentials.
type nodeView struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Source string  `json:"source"`
	Region string  `json:"region"`
	City   string  `json:"city"`
	Type   string  `json:"type"`
	UDP    bool    `json:"udp"`
	Rate   float64 `json:"rate"`
}

func failureLabel(reason string) string {
	switch reason {
	case "timeout":
		return "请求超时"
	case "dns":
		return "DNS 失败"
	case "tls":
		return "TLS 失败"
	case "connect":
		return "连接失败"
	case "core":
		return "内核异常"
	}
	if code, ok := strings.CutPrefix(reason, "http_"); ok && len(code) == 3 {
		if n, err := strconv.Atoi(code); err == nil && n >= 100 && n <= 599 {
			return "HTTP " + code
		}
	}
	return "测速失败"
}

func (s *Service) view(light bool) any { return s.snapshot(light, "") }

func (s *Service) snapshot(light bool, since string) any {
	return s.snapshotView(viewRequest{light: light, since: since, scope: "all"})
}

type viewRequest struct {
	light, delta, patch                        bool
	since, scope, epoch, knownHealth, revision string
	after                                      uint64
}

func publicSample(h health) sampleView {
	v := sampleView{health: h}
	if h.Fails > 0 {
		v.Failure = failureLabel(h.Reason)
	}
	return v
}

// A full replacement is mandatory on a new owner, edited plan, malformed
// cursor or journal overrun. Expiry and pin changes can have no sample data.
func (r *router) sampleChanges(stamp string) (map[string]sampleView, bool) {
	epoch, rest, ok := strings.Cut(stamp, ".")
	if !ok || epoch != r.epoch {
		return nil, false
	}
	version, deadline, ok := strings.Cut(rest, ".")
	if !ok {
		return nil, false
	}
	if _, err := strconv.ParseInt(deadline, 36, 64); err != nil {
		return nil, false
	}
	since, err := strconv.ParseUint(version, 36, 64)
	if err != nil || since < r.healthFloor || since > r.healthVersion || r.healthVersion-since > uint64(len(r.changedNodes)) {
		return nil, false
	}
	changes := make(map[string]sampleView)
	for since < r.healthVersion {
		since++
		id := r.changedNodes[since%uint64(len(r.changedNodes))]
		if id != "" {
			changes[id] = publicSample(r.samples[id])
		}
	}
	return changes, true
}

// snapshotView keeps the original unfiltered response for existing clients.
// A remote low-bandwidth page can instead ask for the current view, retain
// previously received samples while idle, and append log entries after a
// sequence number. The server must do this before JSON serialisation: gzip
// alone still requires sending and reconstructing the same large object.
func (s *Service) snapshotView(req viewRequest) any {
	light, delta, scope := req.light, req.delta, req.scope
	since, epoch, knownHealth, after := req.since, req.epoch, req.knownHealth, req.after
	// The desktop displays core availability even while idle. PATH discovery
	// has its own one-minute cache and must run outside the router mutex.
	desktop := scope == "desktop"
	core := desktop && runner.Binary() != ""
	s.capture.RLock()
	defer s.capture.RUnlock()
	v := s.live.Load()
	r := v.rt
	running := v.gw != nil && (v.core == nil || v.core.Alive())
	testing, progress, total := s.testing.Load(), s.progress.Load(), s.total.Load()
	exit, exitVersion := s.exit.statusAndVersion()
	r.mu.Lock()
	// A stale configuration needs one complete snapshot, not a discarded
	// health response followed by another round trip to the same owner.
	if light && delta && req.revision != "" && (req.revision != v.c.Revision || desktop && epoch != r.epoch) {
		light, delta, scope, since = false, false, "all", ""
	}
	now := time.Now().Unix()
	healthStamp := r.epoch + "." + strconv.FormatUint(r.healthVersion, 36)
	if delta || !light {
		healthStamp += "." + strconv.FormatInt(r.expiry(now), 36)
	}
	stamp := v.c.Revision + "." + healthStamp + "." + strconv.FormatUint(r.updates, 36) + "." + strconv.FormatUint(exitVersion, 36) + "." + strconv.Itoa(int(progress)) + "." + strconv.Itoa(int(total)) + "." + strconv.FormatBool(testing) + "." + strconv.FormatBool(running) + "." + scope
	if desktop && light {
		stamp += "." + strconv.FormatBool(core)
	}
	if !delta {
		stamp += "." + strconv.FormatInt(now/15, 36)
	}
	healthMatches := !req.patch || (scope != "groups" && scope != "desktop") || knownHealth == healthStamp
	if since != "" && since == stamp && healthMatches && (epoch == "" || epoch == r.epoch) {
		r.mu.Unlock()
		return struct {
			Unchanged bool `json:"unchanged"`
		}{true}
	}
	out := map[string]any{
		"revision": v.c.Revision, "enabled": v.c.Enabled, "running": running,
		"warning": v.warning, "testing": testing, "progress": progress, "total": total,
		"rollback": v.rollback, "exitRoute": exit, "stamp": stamp,
	}
	if desktop {
		out["core"] = core
	}
	chosen, _ := r.chooseLocked("tcp", "", now)
	out["chosen"] = chosen
	if r.pinned.until > now {
		out["pinned"] = r.pinned.id
		out["until"] = r.pinned.until
	}
	out["direct"] = r.direct
	out["proxied"] = r.proxied
	out["failed"] = r.failed
	if scope == "trace" || scope == "all" || scope == "desktop" {
		// A reset or restart invalidates even an in-range cursor. After ring eviction
		// replace the client's log instead of joining two disconnected histories.
		events := r.events
		if delta {
			out["eventsCount"] = len(events)
		}
		appendOnly := delta && (epoch == "" || epoch == r.epoch) && after <= r.updates && (len(events) == 0 || after >= events[0].Seq-1)
		next := uint64(0)
		if appendOnly {
			next = after
			for len(events) > 0 && events[0].Seq <= after {
				events = events[1:]
			}
		}
		if len(events) > 0 {
			next = events[len(events)-1].Seq
		}
		out["events"], out["eventsNext"], out["eventsEpoch"] = slices.Clone(events), next, r.epoch
		out["eventsDelta"], out["eventsReset"] = appendOnly, !appendOnly
	}
	// Connection events update counters frequently. Reuse the full health history
	// in the browser until a probe, manual action or timeout changes it.
	if scope == "all" || (scope == "groups" || scope == "desktop") && (!delta || knownHealth != healthStamp) {
		out["healthStamp"] = healthStamp
		if !light || scope != "all" && knownHealth == "" {
			out["members"] = r.plan.members
		}
		if light && delta && req.patch && scope != "all" {
			if changes, ok := r.sampleChanges(knownHealth); ok {
				out["sampleChanges"] = changes
			}
		}
		if out["sampleChanges"] == nil {
			samples := make(map[string]sampleView, len(r.samples))
			for k, h := range r.samples {
				samples[k] = publicSample(h)
			}
			out["samples"] = samples
		}
		good := make(map[string]int, len(r.plan.groups))
		for _, g := range r.plan.groups {
			good[g.ID] = r.ranking(g, false, now).good
		}
		out["good"] = good
	}
	r.mu.Unlock()
	// A revision change triggers one complete reload in the browser.
	if !light || !delta && scope == "sources" {
		sources := make([]any, 0, len(v.c.Sources))
		for _, f := range v.c.Sources {
			nodes := make([]nodeView, 0, len(f.Nodes))
			for _, n := range f.Nodes {
				nodes = append(nodes, nodeView{ID: n.ID, Name: n.Name, Source: n.Source, Region: n.Region, City: n.City, Type: n.Type, UDP: n.UDP, Rate: n.Rate})
			}
			sources = append(sources, map[string]any{"id": f.ID, "name": f.Name, "remote": f.URL != "", "updated": f.Updated, "disabled": f.Disabled, "quota": f.Quota, "nodes": nodes})
		}
		out["core"] = runner.Binary() != ""
		out["sources"] = sources
	}
	if !light || !delta && scope == "settings" {
		out["groups"] = v.c.Groups
		out["rules"] = v.c.Rules
	}
	if !light || !delta && (scope == "settings" || scope == "sources") {
		out["preferences"] = v.c.Preferences
	}
	return out
}
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if s.serveDNSPlan(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		query := r.URL.Query()
		light := query.Get("live") == "1"
		if host := query.Get("host"); host != "" {
			host = strings.ToLower(strings.TrimSpace(host))
			if !validHost(host) {
				http.Error(w, "请输入域名或 IP，无需网址前缀", 400)
				return
			}
			v := s.live.Load()
			network := "tcp"
			if query.Get("udp") == "1" {
				network = "udp"
			}
			port, e := strconv.Atoi(query.Get("port"))
			if e != nil || port < 1 || port > 65535 {
				port = 443
			}
			addr := net.JoinHostPort(host, strconv.Itoa(port))
			d, ids := v.rt.choose(network, addr)
			direct := gateway.Protected(addr) || v.c.Preferences.Mode == "direct"
			exit := v.c.Preferences.FollowExit && v.c.Preferences.Mode == "auto" && !direct && s.exit.active()
			cached := !exit && !direct && v.gw != nil && v.gw.Cached(network, addr)
			if exit {
				ids = nil
				d = decision{Why: "本机公网请求交给 Tailscale 出口"}
			} else if direct {
				ids = nil
				d = decision{Why: "内网、管理目标或直连模式"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choice": d, "ids": ids, "cached": cached, "direct": direct, "exit": exit})
			return
		}
		scope := query.Get("scope")
		if scope != "groups" && scope != "trace" && scope != "settings" && scope != "sources" && scope != "desktop" {
			scope = "all"
		}
		delta := query.Get("delta") == "1"
		var after uint64
		if raw := query.Get("after"); raw != "" {
			parsed, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				http.Error(w, "记录位置无效", 400)
				return
			}
			after = parsed
		}
		_ = json.NewEncoder(w).Encode(s.snapshotView(viewRequest{
			light: light, scope: scope, delta: delta, patch: query.Get("patch") == "1", revision: query.Get("revision"),
			since: query.Get("since"), epoch: query.Get("epoch"), knownHealth: query.Get("health"), after: after,
		}))
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "请求方法不支持", 405)
		return
	}
	var a command
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil || dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "请求无效或内容过大", 400)
		return
	}
	if !s.tx.TryLock() {
		http.Error(w, "另一项操作正在执行，请稍后重试", 409)
		return
	}
	defer s.tx.Unlock()
	v := s.live.Load()
	if s.ctx.Err() != nil || s.broken {
		http.Error(w, "当前服务只读", 409)
		return
	}
	if v.c.Revision != a.Revision {
		http.Error(w, "其他页面已修改配置，请刷新后重试", 409)
		return
	}
	if a.Op == "preview" {
		data, err := s.stage(r.Context(), v, a)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		_ = json.NewEncoder(w).Encode(data)
		return
	}
	if err := s.edit(v, a); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	_ = json.NewEncoder(w).Encode(s.view(false))
}
func (s *Service) edit(v *runtime, a command) error {
	c := v.c
	r := v.rt
	msg := "已更新配置"
	switch a.Op {
	case "apply":
		if s.pending == nil || s.pending.key != a.Ticket || time.Now().After(s.pending.until) {
			return errors.New("预览已过期，请重新导入")
		}
		c = merge(c, s.pending.changes)
		msg = "订阅与节点组已同步"
		if s.pending.metadataOnly {
			if err := s.saveRefreshConfig(v, c, s.pending.changes); err != nil {
				return err
			}
			s.pending = nil
			r.log(msg, true)
			return nil
		}
	case "cancel":
		if s.pending != nil && s.pending.key == a.Ticket {
			s.pending = nil
		}
		return nil
	case "switch":
		c.Enabled = a.Enable
		msg = "已关闭本机代理"
		if c.Enabled {
			msg = "本机代理已启动"
		}
	case "settings":
		c.Preferences = a.Preferences
		if c.Preferences.LowBandwidth && c.Preferences.Interval < lowBandwidthSeconds {
			c.Preferences.Interval = lowBandwidthSeconds
		}
	case "groups":
		c.Groups = slices.Clone(a.Groups)
		before := map[string]bool{}
		for _, g := range v.c.Groups {
			before[g.ID] = true
		}
		for i, g := range c.Groups {
			if g.ID == "" {
				c.Groups[i].ID = rand.Text()
			} else if !before[g.ID] {
				return errors.New("节点组已变化，请刷新")
			}
		}
		if len(c.Groups) == 0 && c.Enabled && c.Preferences.Mode != "direct" {
			return errors.New("请先关闭代理再移除最后一个组")
		}
		msg = "组成员和优先级已保存"
	case "rules":
		c.Rules = a.Rules
		msg = "业务策略已更新"
	case "remove", "source", "rename":
		i := slices.IndexFunc(c.Sources, func(f Source) bool { return f.ID == a.ID })
		if i < 0 {
			return errors.New("未找到订阅")
		}
		c.Sources = slices.Clone(c.Sources)
		if a.Op == "remove" {
			c.Sources = slices.Delete(c.Sources, i, i+1)
			msg = "订阅和旧备份已移除"
		} else if a.Op == "rename" {
			c.Sources[i].Name = strings.TrimSpace(a.Name)
		} else {
			c.Sources[i].Disabled = !a.Enable
		}
	case "undo":
		prev, err := load(s.dir + "/previous.json")
		if err != nil {
			return errors.New("未找到可恢复的配置")
		}
		prev.Enabled = c.Enabled
		c = prev
		msg = "已恢复上一份配置"
	case "pin", "avoid":
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.plan.nodes[a.ID]; !ok || a.Minutes < 0 || a.Minutes > 1440 {
			return errors.New("节点不存在或时长无效")
		}
		until := time.Now().Unix() + int64(a.Minutes)*60
		r.updates++
		if a.Op == "pin" {
			r.noteHealthChange("")
			r.pinned = memory{a.ID, until}
		} else {
			r.noteHealthChange(a.ID)
			h := r.samples[a.ID]
			h.Avoid = until
			r.samples[a.ID] = h
			r.invalidateNode(a.ID)
		}
		return nil
	case "clear":
		if v.gw != nil {
			v.gw.Clear()
		}
		r.mu.Lock()
		clear(r.sites)
		clear(r.faults)
		clear(r.passive)
		r.activityAt = 0
		r.epoch = rand.Text()
		r.events = nil
		r.updates++
		r.direct = 0
		r.proxied = 0
		r.failed = 0
		r.mu.Unlock()
		return nil
	case "test":
		if runner.Binary() == "" {
			return errors.New("请安装 Mihomo 或指定 SMARTCLASH_MIHOMO 后重启")
		}
		ids := r.plan.members[a.ID]
		if _, ok := r.plan.nodes[a.ID]; ok {
			ids = []string{a.ID}
		}
		if a.ID == "" {
			seen := map[string]bool{}
			for _, g := range r.plan.groups {
				for _, id := range r.plan.members[g.ID] {
					if !seen[id] {
						ids = append(ids, id)
						seen[id] = true
					}
				}
			}
		}
		return s.test(v, ids, true)
	case "stopTest":
		s.generation.Add(1)
		return nil
	default:
		return errors.New("未知操作")
	}
	err := s.install(c, true, a.Op)
	if err == nil {
		r.log(msg, true)
	}
	return err
}
