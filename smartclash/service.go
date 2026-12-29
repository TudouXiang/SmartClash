package smartclash

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"smartclash.app/smartclash/gateway"
	"smartclash.app/smartclash/runner"
	"sync"
	"sync/atomic"
	"time"
)

type runtime struct {
	c        config
	rt       *router
	gw       *gateway.Server
	core     *runner.Core
	warning  string
	rollback bool
}
type Service struct {
	dir           string
	tx            sync.Mutex
	capture       sync.RWMutex
	live          atomic.Pointer[runtime]
	ctx           context.Context
	cancel        context.CancelFunc
	stop          sync.WaitGroup
	pending       *preview
	testing       atomic.Bool
	progress      atomic.Int32
	total         atomic.Int32
	generation    atomic.Uint64
	broken        bool
	fetchAt       time.Time
	nextProbe     time.Time
	nextRecovery  time.Time
	refreshCursor int
	cursor        int
	exit          exitWatcher
}

func Open(dir string, port int) *Service {
	s := &Service{dir: dir}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	c := initial(port)
	warn := ""
	stored, err := load(filepath.Join(dir, "smart.json"))
	if err == nil {
		c = stored
	} else if !os.IsNotExist(err) {
		warn = "本地数据异常，已停止写入。请检查 smart.json 或恢复备份。"
		s.broken = true
	}
	_, err = os.Stat(filepath.Join(dir, "previous.json"))
	s.exit.onChange = func() {
		if v := s.live.Load(); v != nil && v.gw != nil {
			v.gw.Clear()
		}
	}
	s.live.Store(&runtime{c: c, rt: newRouter(compile(c)), warning: warn, rollback: err == nil})
	s.exit.configure(c.Preferences.FollowExit, c.Enabled && c.Preferences.Mode == "auto")
	return s
}
func (s *Service) Run() {
	s.tx.Lock()
	defer s.tx.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if c := s.live.Load().c; c.Enabled && !s.broken {
		if err := s.install(c, false, "boot"); err != nil {
			v := *s.live.Load()
			v.warning = err.Error()
			s.live.Store(&v)
		}
	}
	s.exit.tick(time.Now())
	s.stop.Go(s.loop)
}
func (s *Service) Status() (bool, int) {
	v := s.live.Load()
	return v.gw != nil && (v.core == nil || v.core.Alive()), v.c.Preferences.Port
}
func (s *Service) Close() {
	s.cancel()
	s.tx.Lock()
	v := s.live.Load()
	if v.gw != nil {
		v.gw.Close()
	}
	if v.core != nil {
		v.core.Close()
	}
	s.tx.Unlock()
	s.exit.close()
	s.stop.Wait()
}

func load(path string) (config, error) {
	var c config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, e
	}
	if json.Unmarshal(b, &c) != nil || c.Revision == "" || c.validate() != nil {
		return config{}, errors.New("配置文件不可用")
	}
	return c, nil
}
func persist(path string, c any) error {
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return errors.New("无法创建数据目录")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".smart-*")
	if err != nil {
		return errors.New("无法写入数据目录")
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || os.Rename(f.Name(), path) != nil {
		return errors.New("无法保存配置，原文件保持不变")
	}
	return nil
}
func activeNodes(p *plan) []runner.Node {
	nodes := make([]runner.Node, 0, len(p.nodes))
	for id, n := range p.nodes {
		nodes = append(nodes, runner.Node{ID: id, Proxy: n.Proxy})
	}
	return nodes
}
func (s *Service) install(c config, save bool, reason string) error {
	if err := c.validate(); err != nil {
		return err
	}
	old := s.live.Load()
	p := compile(c)
	changed := reason == "apply" || reason == "remove" || reason == "source" || reason == "undo" || reason == "boot"
	n := &runtime{c: c, rt: old.rt, rollback: old.rollback}
	var cfg gateway.Config
	if c.Enabled {
		pref := c.Preferences
		if pref.Mode != "direct" {
			any := false
			for _, m := range p.members {
				if len(m) > 0 {
					any = true
					break
				}
			}
			if !any {
				return errors.New("请先在节点组中加入可用节点")
			}
			if old.core != nil && !changed && old.core.Alive() {
				n.core = old.core
			} else {
				ctx, cancel := context.WithTimeout(s.ctx, 14*time.Second)
				defer cancel()
				var err error
				n.core, err = runner.Start(ctx, s.dir, activeNodes(p))
				if err != nil {
					return err
				}
			}
		}
		cfg = gateway.Config{Mode: pref.Mode, Timeout: time.Duration(pref.Timeout) * time.Millisecond, TTL: time.Duration(pref.TTL) * time.Minute, Candidates: n.rt.candidates, Report: n.rt.report,
			RealDNS: pref.RealDNS, FollowExit: pref.FollowExit, ExitActive: s.exit.active,
			Dial: func(ctx context.Context, network, id, address string) (net.Conn, error) {
				if n.core == nil {
					return nil, errors.New("内核未运行")
				}
				if network == "udp" {
					return n.core.Packet(ctx, id, address)
				}
				return n.core.Dial(ctx, id, address)
			}}
		if old.gw != nil && old.gw.Port() == pref.Port {
			n.gw = old.gw
		}
	}
	published := false
	defer func() {
		if !published {
			if n.gw != nil && n.gw != old.gw {
				n.gw.Close()
			}
			if n.core != nil && n.core != old.core {
				n.core.Close()
			}
		}
	}()
	if n.gw == nil && c.Enabled {
		var err error
		n.gw, err = gateway.Start(c.Preferences.Port, cfg)
		if err != nil {
			return err
		}
	}
	if save {
		n.c.Revision = rand.Text()
		backup := filepath.Join(s.dir, "previous.json")
		if reason == "remove" {
			if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
				return errors.New("无法清理旧订阅备份")
			}
			n.rollback = false
		} else if old.c.Revision != "initial" && reason != "switch" {
			if err := persist(backup, old.c); err != nil {
				return err
			}
			n.rollback = true
		}
		if err := persist(filepath.Join(s.dir, "smart.json"), n.c); err != nil {
			return err
		}
	}
	s.capture.Lock()
	s.generation.Add(1)
	n.rt.reset(p)
	if n.gw != nil && n.gw == old.gw {
		n.gw.Update(cfg)
	}
	s.live.Store(n)
	s.capture.Unlock()
	s.exit.configure(c.Preferences.FollowExit, c.Enabled && c.Preferences.Mode == "auto")
	published = true
	s.pending = nil
	if old.gw != nil && old.gw != n.gw {
		old.gw.Close()
	}
	if old.core != nil && old.core != n.core {
		old.core.Close()
	}
	s.nextProbe = time.Time{}
	s.nextRecovery = time.Time{}
	return nil
}
func (v *runtime) needsRecovery() bool {
	return v.c.Enabled && (v.gw == nil || (v.c.Preferences.Mode != "direct" && (v.core == nil || !v.core.Alive())))
}

// Advance even on failure so a broken subscription cannot starve other feeds.
func (s *Service) dueSource(sources []Source, now int64) string {
	for j := range sources {
		i := (s.refreshCursor + j) % len(sources)
		f := sources[i]
		if f.Disabled || f.URL == "" {
			continue
		}
		next := max(f.NextCheck, f.RetryAfter)
		if next == 0 {
			next = f.Updated + 21600
		}
		if now >= next {
			s.refreshCursor = (i + 1) % len(sources)
			return f.ID
		}
	}
	return ""
}
func (s *Service) loop() {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			s.exit.tick(now)
			if !s.tx.TryLock() {
				continue
			}
			if s.pending != nil && now.After(s.pending.until) {
				s.pending = nil
			}
			v := s.live.Load()
			if v.needsRecovery() {
				if !now.Before(s.nextRecovery) {
					err := s.install(v.c, false, "boot")
					if err != nil {
						v.rt.log("内核异常，稍后重试", false)
						s.nextRecovery = now.Add(time.Minute)
					} else {
						v.rt.log("代理服务已恢复", true)
						v = s.live.Load()
					}
				}
			} else if v.c.Preferences.LowBandwidth && v.core != nil && s.nextProbe.IsZero() {
				// Start the low bandwidth period at boot (or after recovery).
				// This doesn't count as activity and makes no network request.
				s.nextProbe = now.Add(lowBandwidthGap(v.c.Preferences))
			} else if v.core != nil && !now.Before(s.nextProbe) && !s.testing.Load() {
				ids, gap := s.nextBatch(v, now)
				if len(ids) > 0 {
					s.test(v, ids, false)
				}
				s.nextProbe = now.Add(gap)
			}
			var src string
			if v.c.Preferences.Refresh && v.c.Enabled && !s.broken && s.pending == nil && now.After(s.fetchAt) && (!v.c.Preferences.LowBandwidth || v.rt.active(now)) {
				s.fetchAt = now.Add(5 * time.Minute)
				src = s.dueSource(v.c.Sources, now.Unix())
			}
			s.tx.Unlock()
			if src != "" {
				s.autoRefresh(v, src)
			}
		}
	}
}

// Low bandwidth uses a separate, deliberately small batch. The first tick
// arms the timer without network I/O. Idle rounds still advance the schedule
// over time, so becoming busy cannot trigger an overdue burst. Only recent
// local traffic, excluding management-plane forwarded events, is a trigger.
func (s *Service) nextBatch(v *runtime, now time.Time) ([]string, time.Duration) {
	p := v.c.Preferences
	gap := time.Duration(p.Interval) * time.Second
	if !p.LowBandwidth {
		return s.rotate(v), gap
	}
	gap = lowBandwidthGap(p)
	if !v.rt.active(now) {
		return nil, gap
	}
	return s.rotateLowBandwidth(v, now.Unix()), gap
}

func (r *router) active(at time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	gap := int64(lowBandwidthGap(r.plan.p) / time.Second)
	return r.activityAt > 0 && at.Unix() >= r.activityAt && at.Unix()-r.activityAt <= gap
}

func (s *Service) rotateLowBandwidth(v *runtime, now int64) []string {
	r := v.rt
	r.mu.Lock()
	defer r.mu.Unlock()
	// Index recent successes once. A node can belong to several subscriptions
	// and groups, and repeatedly scanning every site here blocks the data path.
	recent := make(map[string]int64)
	for _, hint := range r.passive {
		if hint.successAt > hint.failedAt && now-hint.successAt <= lowBandwidthSeconds && hint.successAt > recent[hint.node] {
			recent[hint.node] = hint.successAt
		}
	}
	var primary string
	var lastSuccess int64
	for _, g := range r.plan.groups {
		for _, row := range r.ranks(g, false, now) {
			if primary == "" || recent[row.id] > lastSuccess {
				primary, lastSuccess = row.id, recent[row.id]
			}
		}
	}
	// Rotate the second slot even if the first candidate stays healthy.
	// Include temporarily blocked nodes so they can recover. A manual avoid
	// is respected until expiry. byNode gives each overlapping member one turn.
	var own, other []string
	firstGroup := -1
	if primary != "" {
		firstGroup = r.plan.byNode[primary][0]
	}
	for i, g := range r.plan.groups {
		for _, id := range r.plan.members[g.ID] {
			if id == primary || r.plan.byNode[id][0] != i || r.samples[id].Avoid > now {
				continue
			}
			if i == firstGroup {
				own = append(own, id)
			} else {
				other = append(other, id)
			}
		}
	}
	ids := make([]string, 0, 2)
	if primary != "" {
		ids = append(ids, primary)
	}
	pool, index := other, s.cursor
	if len(own) > 0 && len(other) > 0 {
		if index%2 != 0 {
			pool = own
		}
		index /= 2
	} else if len(other) == 0 {
		pool = own
	}
	if len(pool) > 0 {
		ids = append(ids, pool[index%len(pool)])
	}
	s.cursor++
	return ids
}

// Deduplicate overlapping groups. Keep testing the active candidate and
// rotate backups so large subscriptions do not monopolize the device.
func (s *Service) rotate(v *runtime) []string {
	r := v.rt
	r.mu.Lock()
	defer r.mu.Unlock()
	var pool, out []string
	visited := map[string]bool{}
	for _, g := range r.plan.groups {
		ranked := r.ranks(g, false, time.Now().Unix())
		if len(ranked) > 0 && !visited[ranked[0].id] && len(out) < 4 {
			out = append(out, ranked[0].id)
			visited[ranked[0].id] = true
		}
		for _, id := range r.plan.members[g.ID] {
			if !visited[id] {
				visited[id] = true
				pool = append(pool, id)
			}
		}
	}
	if len(pool) > 0 {
		n := min(len(pool), 16-len(out))
		for i := 0; i < n; i++ {
			out = append(out, pool[(s.cursor+i)%len(pool)])
		}
		s.cursor = (s.cursor + n) % len(pool)
	}
	return out
}
func (s *Service) test(v *runtime, ids []string, manual bool) error {
	if len(ids) == 0 {
		return errors.New("没有可测速节点")
	}
	if !s.testing.CompareAndSwap(false, true) {
		return errors.New("上一轮检测尚未结束")
	}
	gen := s.generation.Load()
	s.progress.Store(0)
	s.total.Store(int32(len(ids)))
	ids = slices.Clone(ids)
	var temp []runner.Node
	if v.core == nil {
		for _, id := range ids {
			temp = append(temp, runner.Node{ID: id, Proxy: v.rt.plan.nodes[id].Proxy})
		}
	}
	s.stop.Go(func() {
		defer s.testing.Store(false)
		core := v.core
		if core == nil {
			var e error
			core, e = runner.Start(s.ctx, s.dir, temp)
			if e != nil {
				v.rt.log("无法启动测速内核，请检查 Mihomo", false)
				return
			}
			defer core.Close()
		}
		var wg sync.WaitGroup
		jobs := make(chan string)
		workers := probeWorkers(len(ids), manual, v.c.Preferences.LowBandwidth)
		for range workers {
			wg.Go(func() {
				for id := range jobs {
					if s.ctx.Err() != nil || s.generation.Load() != gen {
						continue
					}
					ctx, cancel := context.WithTimeout(s.ctx, 5500*time.Millisecond)
					d, err := core.Delay(ctx, id, tests[v.c.Preferences.Target])
					cancel()
					s.recordProbe(v, gen, id, d, err)
				}
			})
		}
		for _, id := range ids {
			jobs <- id
		}
		close(jobs)
		wg.Wait()
		if manual && s.generation.Load() == gen {
			v.rt.log("测速完成", true)
		}
	})
	return nil
}

func probeWorkers(count int, manual, lowBandwidth bool) int {
	if !manual && lowBandwidth {
		return min(1, count)
	}
	return min(4, count)
}

// Changing targets and publishing results use the same lock order as snapshot.
// A probe from a retired generation must not land in the new target's history.
func (s *Service) recordProbe(v *runtime, gen uint64, id string, d time.Duration, err error) {
	ms := max(1, int(d.Milliseconds()))
	if err != nil {
		ms = 0
	}
	reason := runner.FailureReason(err)
	s.capture.RLock()
	defer s.capture.RUnlock()
	if s.generation.Load() != gen || s.ctx.Err() != nil {
		return
	}
	v.rt.sampleResult(id, ms, time.Now().Unix(), reason)
	s.progress.Add(1)
}
