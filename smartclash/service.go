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
	s.live.Store(&runtime{c: c, rt: newRouter(compile(c)), warning: warn, rollback: err == nil})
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
func persist(path string, c config) error {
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
		if !f.Disabled && f.URL != "" && now-f.Updated >= 21600 {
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
			} else if v.core != nil && now.After(s.nextProbe) && !s.testing.Load() {
				ids := s.rotate(v)
				if len(ids) > 0 {
					s.test(v, ids, false)
				}
				s.nextProbe = now.Add(time.Duration(v.c.Preferences.Interval) * time.Second)
			}
			var src string
			if v.c.Preferences.Refresh && v.c.Enabled && !s.broken && s.pending == nil && now.After(s.fetchAt) {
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
		for range min(4, len(ids)) {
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
