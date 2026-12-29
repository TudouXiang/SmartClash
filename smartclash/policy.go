// Package smartclash is shared by the Orbit plugin and the standalone app.
// Only the operator's local, explicitly started gateway consumes these rules.
package smartclash

import (
	"crypto/rand"
	"errors"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"smartclash.app/smartclash/feed"
	"smartclash.app/smartclash/gateway"
)

type Source struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	URL      string      `json:"url,omitempty"`
	Updated  int64       `json:"updated"`
	Disabled bool        `json:"disabled"`
	Quota    feed.Quota  `json:"quota"`
	Nodes    []feed.Node `json:"nodes"`
	// Validators are private server state. URL changes must never reuse them.
	URLHash    string `json:"urlHash,omitempty"`
	ETag       string `json:"etag,omitempty"`
	Modified   string `json:"modified,omitempty"`
	NextCheck  int64  `json:"nextCheck,omitempty"`
	RetryAfter int64  `json:"retryAfter,omitempty"`
}

type Group struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Limit   int      `json:"limit"`
	Style   string   `json:"style"`
	Auto    bool     `json:"auto"`
	Sources []string `json:"sources"`
	Regions []string `json:"regions"`
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}
type Rule struct {
	Site   string   `json:"site"`
	Groups []string `json:"groups"`
}
type Preferences struct {
	Port         int    `json:"port"`
	Mode         string `json:"mode"`
	Interval     int    `json:"interval"`
	Target       string `json:"target"`
	Timeout      int    `json:"timeout"`
	TTL          int    `json:"ttl"`
	Refresh      bool   `json:"refresh"`
	Sticky       bool   `json:"sticky"`
	Rounds       int    `json:"rounds"`
	LowBandwidth bool   `json:"lowBandwidth"`
	RealDNS      bool   `json:"realDNS"`
	FollowExit   bool   `json:"followExit"`
}
type config struct {
	Revision    string      `json:"revision"`
	Preferences Preferences `json:"preferences"`
	Enabled     bool        `json:"enabled"`
	Sources     []Source    `json:"sources"`
	Groups      []Group     `json:"groups"`
	Rules       []Rule      `json:"rules"`
}

var tests = map[string]string{"github": "https://api.github.com/", "microsoft": "https://www.msftconnecttest.com/connecttest.txt", "cloudflare": "https://cp.cloudflare.com/generate_204", "google": "https://www.gstatic.com/generate_204"}

func initial(port int) config {
	return config{Revision: "initial", Preferences: Preferences{Mode: "auto", Port: port, Interval: 60, Timeout: 1500, TTL: 5, Target: "cloudflare", Sticky: true, Rounds: 2}, Groups: []Group{}, Rules: []Rule{}, Sources: []Source{}}
}
func validName(s string) bool {
	return len(s) > 0 && utf8.RuneCountInString(s) <= 48 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "<>") && !strings.Contains(s, "://") && strings.IndexFunc(s, unicode.IsControl) < 0
}
func validHost(name string) bool {
	if len(name) > 253 || name == "" || strings.ToLower(name) != name {
		return false
	}
	if net.ParseIP(name) != nil {
		return true
	}
	for _, l := range strings.Split(name, ".") {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, v := range l {
			if !(v >= 'a' && v <= 'z' || v >= '0' && v <= '9' || v == '-') {
				return false
			}
		}
	}
	return true
}
func (c config) validate() error {
	p := c.Preferences
	if p.Port < 1024 || p.Port > 65535 || !slices.Contains([]string{"auto", "proxy", "direct"}, p.Mode) || p.Interval < 15 || p.Interval > 3600 || p.TTL < 1 || p.TTL > 120 || p.Timeout < 300 || p.Timeout > 15000 || p.Rounds < 1 || p.Rounds > 5 || tests[p.Target] == "" {
		return errors.New("请检查端口、测速目标与时间设置")
	}
	if len(c.Groups) > 64 || len(c.Sources) > 32 || len(c.Rules) > 128 {
		return errors.New("最多支持 32 个订阅、64 个节点组及 128 条业务策略")
	}
	seen := map[string]bool{}
	count := 0
	for _, s := range c.Sources {
		if !validName(s.Name) || !validName(s.ID) || seen[s.ID] || len(s.Nodes) == 0 {
			return errors.New("订阅无效或重复")
		}
		seen[s.ID] = true
		for _, n := range s.Nodes {
			if n.Source != s.ID || !validName(n.ID) || seen[n.ID] || n.Proxy == nil {
				return errors.New("节点编号或来源无效")
			}
			seen[n.ID] = true
			count++
		}
	}
	if count > 4096 {
		return errors.New("节点总数不能超过 4096 个")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, g := range c.Groups {
		if !validName(g.ID) || ids[g.ID] || !validName(g.Name) || names[g.Name] || g.Limit < 1 || g.Limit > 5000 || !slices.Contains([]string{"balance", "stable", "speed", "order", "cost"}, g.Style) {
			return errors.New("请检查组名、顺序和延迟上限，组名不能重复")
		}
		names[g.Name] = true
		ids[g.ID] = true
		for _, list := range [][]string{g.Include, g.Exclude, g.Regions, g.Sources} {
			if len(list) > 4096 {
				return errors.New("筛选条目过多")
			}
			keys := make(map[string]bool, len(list))
			for _, k := range list {
				if !validName(k) || keys[k] {
					return errors.New("请检查重复或无效的筛选条件")
				}
				keys[k] = true
			}
		}
	}
	sites := map[string]bool{}
	for _, r := range c.Rules {
		if !validHost(r.Site) || sites[r.Site] || len(r.Groups) == 0 {
			return errors.New("请输入不重复的域名，并选择优先组")
		}
		sites[r.Site] = true
		known := map[string]bool{}
		for _, id := range r.Groups {
			if !ids[id] || known[id] {
				return errors.New("业务策略引用了无效节点组，请重新选择")
			}
			known[id] = true
		}
	}
	return nil
}
func index(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, s := range list {
		m[s] = true
	}
	return m
}

type plan struct {
	p       Preferences
	nodes   map[string]feed.Node
	sources map[string]feed.Quota
	groups  []Group
	members map[string][]string
	byNode  map[string][]int
	byID    map[string]int
	order   []string
	rules   map[string][]string
}

func compile(c config) *plan {
	p := &plan{byNode: map[string][]int{}, byID: map[string]int{}, p: c.Preferences, groups: c.Groups, nodes: map[string]feed.Node{}, members: map[string][]string{}, sources: map[string]feed.Quota{}, rules: make(map[string][]string, len(c.Rules))}
	for _, rule := range c.Rules {
		p.rules[rule.Site] = rule.Groups
	}
	for _, s := range c.Sources {
		if s.Disabled {
			continue
		}
		p.sources[s.ID] = s.Quota
		for _, n := range s.Nodes {
			p.nodes[n.ID] = n
		}
	}
	for i, g := range c.Groups {
		p.byID[g.ID] = i
		p.order = append(p.order, g.ID)
		skip, regions, sources := index(g.Exclude), index(g.Regions), index(g.Sources)
		ids := make([]string, 0)
		for _, id := range g.Include {
			if _, ok := p.nodes[id]; ok && !skip[id] {
				ids = append(ids, id)
				skip[id] = true
			}
		}
		if g.Auto {
			for _, s := range c.Sources {
				if s.Disabled || len(sources) > 0 && !sources[s.ID] {
					continue
				}
				for _, n := range s.Nodes {
					if !skip[n.ID] && (len(regions) == 0 || regions[n.Region] || regions[n.City]) {
						ids = append(ids, n.ID)
					}
				}
			}
		}
		p.members[g.ID] = ids
		for _, id := range ids {
			p.byNode[id] = append(p.byNode[id], i)
		}
	}
	return p
}
func (p *plan) orderFor(host string) ([]string, string) {
	// Walk the host at label boundaries, most specific first. Never treat
	// a partial label as a match (e.g. notexample.org vs example.org).
	for len(p.rules) != 0 && host != "" {
		if groups, ok := p.rules[host]; ok {
			return groups, host
		}
		_, host, _ = strings.Cut(host, ".")
	}
	return p.order, ""
}

type health struct {
	Median  int    `json:"median,omitempty"`
	Reason  string `json:"reason,omitempty"`
	MS      int    `json:"ms"`
	Jitter  int    `json:"jitter"`
	At      int64  `json:"at"`
	Fails   int    `json:"fails"`
	Success int    `json:"success"`
	Samples int    `json:"samples"`
	History []int  `json:"history"`
	Avoid   int64  `json:"avoid"`
}
type memory struct {
	id    string
	until int64
}
type logEntry struct {
	Seq     uint64 `json:"seq,omitempty"`
	At      int64  `json:"at"`
	AtMS    int64  `json:"atMs,omitempty"`
	Site    string `json:"site"`
	Network string `json:"network,omitempty"`
	Port    uint16 `json:"port,omitempty"`
	Source  string `json:"source,omitempty"`
	Device  string `json:"device,omitempty"`
	Node    string `json:"node"`
	Reason  string `json:"reason"`
	OK      bool   `json:"ok"`
	MS      int64  `json:"ms"`
}
type routeKey struct{ group, node string }
type streak struct {
	bad, good int
	blocked   bool
}
type rank struct {
	id    string
	cost  int
	fresh bool
}
type orderKey struct {
	group string
	udp   bool
}
type rankCache struct {
	rows        []rank
	from, until int64
	good        int
}

type router struct {
	epoch                  string
	updates, healthVersion uint64
	// One small, bounded journal for all live clients. Resetting a plan
	// invalidates even a numerically in-range client cursor.
	changedNodes            [128]string
	healthFloor             uint64
	expiryVersion           uint64
	expiryFrom, expiryAt    int64
	mu                      sync.Mutex
	plan                    *plan
	samples                 map[string]health // active target, also projected by the API
	byTarget                map[string]map[string]health
	streaks                 map[routeKey]streak
	sites                   map[string]memory
	faults                  map[string]memory
	cache                   map[orderKey]rankCache
	pinned                  memory
	events                  []logEntry
	direct, proxied, failed uint64
	activityAt              int64
	passive                 map[string]passiveEvidence
}

type passiveEvidence struct {
	node      string
	successAt int64
	failedAt  int64
}

const lowBandwidthSeconds = 300

// Freshness covers a whole idle interval in low bandwidth mode. Otherwise
// six normal probe intervals of silence would erase valid passive evidence
// before the first permitted refresh.
func lowBandwidthGap(p Preferences) time.Duration {
	return time.Duration(max(lowBandwidthSeconds, p.Interval)) * time.Second
}

// A normal business connection is only a hint for choosing a cheap probe.
// It does not add probe history, advance a failure streak, or override the
// user's selection/avoid rules. All health changes still come from tests.
func (r *router) noteTraffic(e gateway.Event, at time.Time) {
	now := at.Unix()
	if !r.plan.p.LowBandwidth || e.Source == "tailscale" || gateway.Protected(e.Address) || e.SystemExit {
		return
	}
	r.activityAt = now
	if e.Node == "" {
		return
	}
	if len(r.passive) >= 2048 {
		clear(r.passive)
	}
	key := e.Network + "|" + e.Address
	if !e.OK {
		r.noteFailure(key, now)
		return
	}
	old := r.passive[key]
	// A full success may have already tried another candidate. Until it ages
	// out, treat the destination as mixed evidence, not a new probe hint.
	if old.failedAt > 0 && now-old.failedAt <= 45 || old.successAt > 0 && now-old.successAt <= 45 {
		return
	}
	old.node, old.successAt = e.Node, now
	r.passive[key] = old
}

func (r *router) noteFailure(key string, now int64) {
	old := r.passive[key]
	if old.failedAt > 0 && now-old.failedAt <= 45 {
		return
	}
	old.failedAt = now
	if old.successAt > 0 && now-old.successAt <= 45 {
		old.successAt = 0
	}
	r.passive[key] = old
}

func newRouter(p *plan) *router {
	samples := map[string]health{}
	return &router{
		epoch: rand.Text(),
		plan:  p, samples: samples, byTarget: map[string]map[string]health{p.p.Target: samples},
		streaks: map[routeKey]streak{}, sites: map[string]memory{}, faults: map[string]memory{}, cache: map[orderKey]rankCache{},
		passive: map[string]passiveEvidence{},
	}
}

// Treat an inactive probe target like an unmeasured one when its last round
// has expired. A fresh round may then start a new streak without stale votes.
func (p *plan) freshness() int64 {
	interval := p.p.Interval
	if p.p.LowBandwidth {
		interval = max(lowBandwidthSeconds, interval)
	}
	return int64(max(180, interval*6))
}

func (r *router) reset(p *plan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().Unix()
	ttl := min(p.freshness(), r.plan.freshness())
	// Each built-in target has an independent, bounded node history. Prune
	// removed nodes even on inactive targets before an undo can re-add them.
	for _, samples := range r.byTarget {
		for id, h := range samples {
			if _, ok := p.nodes[id]; !ok {
				delete(samples, id)
			} else if h.At == 0 || now-h.At > ttl {
				if h.Avoid > now {
					samples[id] = health{Avoid: h.Avoid}
				} else {
					delete(samples, id)
				}
			}
		}
	}
	if p.p.Target != r.plan.p.Target {
		next := r.byTarget[p.p.Target]
		if next == nil {
			next = map[string]health{}
			r.byTarget[p.p.Target] = next
		}
		// Avoid is a manual, node-wide decision. Keep a single copy in the
		// active view so that lifting it will also take effect on return.
		for id, h := range r.samples {
			if h.Avoid == 0 {
				continue
			}
			if h.Avoid > now {
				dst := next[id]
				dst.Avoid = h.Avoid
				next[id] = dst
			}
			h.Avoid = 0
			if h.At == 0 {
				delete(r.samples, id)
			} else {
				r.samples[id] = h
			}
		}
		r.samples = next
	}
	r.plan = p
	r.healthVersion++
	r.healthFloor = r.healthVersion
	clear(r.changedNodes[:])
	clear(r.streaks)
	clear(r.cache)
	clear(r.sites)
	clear(r.faults)
	clear(r.passive)
	r.activityAt = 0
	if _, ok := p.nodes[r.pinned.id]; !ok {
		r.pinned = memory{}
	}
	// Replay each group's raw per-round thresholds, never the rolling score.
	for id, h := range r.samples {
		for _, idx := range p.byNode[id] {
			g := p.groups[idx]
			var s streak
			for _, ms := range h.History {
				s.observe(ms, g.Limit, p.p.Rounds)
			}
			r.streaks[routeKey{g.ID, id}] = s
		}
	}
}
func (s *streak) observe(ms, limit, rounds int) {
	if ms <= 0 || ms > limit {
		s.bad++
		s.good = 0
		if s.bad >= rounds {
			s.blocked = true
		}
	} else {
		s.good++
		s.bad = 0
		if s.good >= rounds {
			s.blocked = false
		}
	}
}
func (r *router) recheck(id string, ms int) {
	for _, idx := range r.plan.byNode[id] {
		g := r.plan.groups[idx]
		k := routeKey{g.ID, id}
		st := r.streaks[k]
		st.observe(ms, g.Limit, r.plan.p.Rounds)
		r.streaks[k] = st
	}
}

// Track typical latency and median absolute deviation (MAD) over the five
// most recent successes. Failures have independent counts and streaks; they
// are not zero-latency successes. The small scratch buffer stays on the stack.
func (h *health) summarize() {
	var recent [5]int
	h.Samples, h.Success = len(h.History), 0
	for i := len(h.History) - 1; i >= 0; i-- {
		if ms := h.History[i]; ms > 0 {
			if h.Success < len(recent) {
				recent[h.Success] = ms
			}
			h.Success++
		}
	}
	h.Median, h.Jitter = 0, 0
	if h.Success == 0 {
		h.MS = 0
		return
	}
	h.MS = recent[0]
	values := recent[:min(h.Success, len(recent))]
	h.Median = middleLatency(values)
	if len(values) >= 3 {
		for i, ms := range values {
			values[i] = max(ms-h.Median, h.Median-ms)
		}
		h.Jitter = middleLatency(values)
	}
}

func middleLatency(values []int) int {
	slices.Sort(values)
	lo, hi := values[(len(values)-1)/2], values[len(values)/2]
	return lo + (hi-lo)/2
}

func (r *router) sample(id string, ms int, at int64) {
	r.sampleResult(id, ms, at, "")
}

func (r *router) noteHealthChange(id string) {
	r.healthVersion++
	r.changedNodes[r.healthVersion%uint64(len(r.changedNodes))] = id
}

func (r *router) sampleResult(id string, ms int, at int64, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.plan.nodes[id]; !ok {
		return
	}
	h := r.samples[id]
	if at < h.At || at <= 0 {
		return
	}
	if h.At != 0 && at-h.At > r.plan.freshness() {
		h = health{Avoid: h.Avoid}
		for _, idx := range r.plan.byNode[id] {
			delete(r.streaks, routeKey{r.plan.groups[idx].ID, id})
		}
	}
	r.updates++
	r.noteHealthChange(id)
	h.At = at
	if ms <= 0 {
		ms = 0
		h.Fails++
		h.Reason = reason
	} else {
		h.Fails = 0
		h.Reason = ""
	}
	// API snapshots can outlive the lock. Publish a new immutable window.
	previous := h.History[max(0, len(h.History)-11):]
	h.History = make([]int, len(previous)+1)
	copy(h.History, previous)
	h.History[len(previous)] = ms
	h.summarize()
	r.samples[id] = h
	r.recheck(id, ms)
	r.invalidateNode(id)
}

// A node can be a member of several groups. Keep unrelated TCP/UDP
// rankings warm while a background measurement batch is running.
func (r *router) invalidateNode(id string) {
	if len(r.cache) == 0 {
		return
	}
	for _, i := range r.plan.byNode[id] {
		gid := r.plan.groups[i].ID
		delete(r.cache, orderKey{gid, false})
		delete(r.cache, orderKey{gid, true})
	}
}
func (r *router) ranks(g Group, udp bool, now int64) []rank {
	return r.ranking(g, udp, now).rows
}

func (r *router) ranking(g Group, udp bool, now int64) rankCache {
	k := orderKey{g.ID, udp}
	if c, ok := r.cache[k]; ok && now >= c.from && now < c.until {
		return c
	}
	rows := make([]rank, 0, len(r.plan.members[g.ID]))
	// Samples, quotas and policy changes invalidate the cache directly.
	// Only avoidance and sample ageing can change an otherwise idle group.
	until := int64(math.MaxInt64)
	good := 0
	ttl := r.plan.freshness()
	for i, id := range r.plan.members[g.ID] {
		n := r.plan.nodes[id]
		h := r.samples[id]
		if udp && !n.UDP {
			continue
		}
		if h.Avoid > now {
			until = min(until, h.Avoid)
			continue
		}
		fresh := h.At > 0 && now-h.At <= ttl
		if fresh {
			until = min(until, h.At+ttl+1)
			if r.streaks[routeKey{g.ID, id}].blocked {
				continue
			}
		}
		cost := h.Median + h.Jitter + 600*(h.Samples-h.Success)/max(1, h.Samples)
		switch g.Style {
		case "order":
			cost = i
		case "speed":
			cost = h.Median
		case "stable":
			cost += h.Jitter*3 + 1500*(h.Samples-h.Success)/max(1, h.Samples)
		case "cost":
			q := r.plan.sources[n.Source]
			if n.Rate > 0 {
				cost += min(5000, int(n.Rate*300))
			} else {
				cost += 400
			}
			if q.Total > 0 && q.Used >= q.Total-q.Total/10 {
				cost += 1500
			}
		}
		// Keep the ranking weights separate from the health bands used by
		// sticky routing and API good counts. A lone high reading does not
		// override an otherwise good median before the raw streak blocks it.
		cost = min(cost, 9999)
		if h.Fails > 0 || (h.MS > g.Limit && h.Median > g.Limit) {
			cost += 10000
		}
		if !fresh {
			cost = 20000 + i
		} else if cost < 10000 {
			good++
		}
		rows = append(rows, rank{id, cost, fresh})
	}
	slices.SortStableFunc(rows, func(a, b rank) int { return a.cost - b.cost })
	c := rankCache{rows: rows, from: now, until: until, good: good}
	r.cache[k] = c
	return c
}

// expiry returns the next moment at which a visible pin, avoid, or fresh
// sample changes meaning. Including it in the polling stamp prevents clients
// from receiving a permanent unchanged response after a timer expires.
func (r *router) expiry(now int64) int64 {
	if r.expiryFrom != 0 && r.expiryVersion == r.healthVersion && now >= r.expiryFrom && (r.expiryAt == 0 || now < r.expiryAt) {
		return r.expiryAt
	}
	var next int64
	consider := func(at int64) {
		if at > now && (next == 0 || at < next) {
			next = at
		}
	}
	consider(r.pinned.until)
	ttl := r.plan.freshness()
	for _, h := range r.samples {
		consider(h.Avoid)
		if h.At > 0 {
			consider(h.At + ttl + 1)
		}
	}
	r.expiryVersion, r.expiryFrom, r.expiryAt = r.healthVersion, now, next
	return next
}

func destination(address string) (string, string) {
	if address == "" {
		return "", ""
	}
	h, port, e := net.SplitHostPort(address)
	if e != nil {
		h = address
	}
	return strings.TrimSuffix(strings.ToLower(h), "."), port
}

type decision struct {
	Group string `json:"group"`
	Node  string `json:"node"`
	Why   string `json:"why"`
	Rule  string `json:"rule"`
}

func faultPrefix(network, host, port string) string {
	return network + "|" + host + "|" + port + "|"
}
func (r *router) choose(network, address string) (decision, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chooseLocked(network, address, time.Now().Unix())
}
func (r *router) chooseLocked(network, address string, now int64) (decision, []string) {
	host, port := destination(address)
	order, rule := r.plan.orderFor(host)
	key := network + "|" + host
	if rule != "" {
		key = network + "|" + rule
	}
	sticky := r.sites[key]
	// Never materialize a large group's entire membership on the dial path.
	const maxAttempts = 12
	out := make([]string, 0, maxAttempts)
	d := decision{Rule: rule, Why: "暂无达标节点"}
	prefix := ""
	if len(r.faults) > 0 {
		prefix = faultPrefix(network, host, port)
	}
	for _, gid := range order {
		idx, ok := r.plan.byID[gid]
		if !ok {
			continue
		}
		rows := r.ranks(r.plan.groups[idx], network == "udp", now)
		start := len(out)
		why := "组内优选"
		var held string
		pin := r.pinned.until > now
		remember := r.plan.p.Sticky && sticky.until > now
		for _, row := range rows {
			id := row.id
			if len(out) == maxAttempts && !(pin && id == r.pinned.id || remember && id == sticky.id) {
				continue
			}
			if slices.Contains(out[:start], id) || len(r.faults) > 0 && r.faults[prefix+id].until > now {
				continue
			}
			if len(out) == start && !row.fresh {
				why = "等待测速，按组内顺序尝试"
			}
			if len(out) < maxAttempts {
				out = append(out, id)
			}
			if pin && id == r.pinned.id {
				why = "临时优先"
				held = id
				pin = false
				remember = false
			}
			if remember && id == sticky.id && row.cost < 10000 {
				held = id
				why = "沿用站点出口"
				remember = false
			}
			if len(out) == maxAttempts && !pin && !remember {
				break
			}
		}
		if len(out) == start {
			continue
		}
		if held != "" {
			j := slices.Index(out[start:], held)
			if j < 0 {
				j = len(out) - start - 1
			}
			copy(out[start+1:], out[start:start+j])
			out[start] = held
		}
		if start == 0 {
			d = decision{Group: gid, Node: out[0], Why: why, Rule: rule}
		}
		if len(out) == maxAttempts {
			break
		}
	}
	return d, out
}
func (r *router) candidates(network, addr string) []string {
	_, ids := r.choose(network, addr)
	return ids
}
func (r *router) add(e logEntry) {
	r.updates++
	if e.Seq == 0 {
		e.Seq = r.updates
	}
	r.events = append(r.events, e)
	if len(r.events) > 160 {
		copy(r.events, r.events[len(r.events)-128:])
		r.events = r.events[:128]
	}
}
func (r *router) log(msg string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add(logEntry{At: time.Now().Unix(), Reason: msg, OK: ok})
}
func (r *router) report(e gateway.Event) {
	host, port := destination(e.Address)
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		n = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	at := time.Now()
	now := at.Unix()
	r.noteTraffic(e, at)
	if !e.OK {
		r.failed++
	} else if e.Node == "" {
		r.direct++
	} else {
		r.proxied++
	}
	if e.Node != "" && e.OK && r.plan.p.Sticky {
		_, site := r.plan.orderFor(host)
		if site == "" {
			site = host
		}
		if len(r.sites) >= 2048 {
			clear(r.sites)
		}
		r.sites[e.Network+"|"+site] = memory{e.Node, now + 600}
	}
	if e.Node != "" && !e.OK {
		if len(r.faults) >= 2048 {
			clear(r.faults)
		}
		r.faults[faultPrefix(e.Network, host, port)+e.Node] = memory{e.Node, now + 45}
	}
	r.add(logEntry{
		At: at.Unix(), AtMS: at.UnixMilli(), Site: host,
		Network: e.Network, Port: uint16(n), Source: e.Source, Device: e.Device,
		Node: e.Node, Reason: e.Reason, OK: e.OK, MS: e.Duration.Milliseconds(),
	})
}
