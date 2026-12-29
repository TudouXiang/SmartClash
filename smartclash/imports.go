package smartclash

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"smartclash.app/smartclash/feed"
	"strings"
	"sync"
	"time"
)

type preview struct {
	key          string
	until        time.Time
	changes      []Source
	metadataOnly bool
}

type refreshSource func(context.Context, string, string, feed.Conditional) (feed.Result, error)

func (f Source) conditional() feed.Conditional {
	return feed.Conditional{URLHash: f.URLHash, ETag: f.ETag, Modified: f.Modified}
}

func (f *Source) applyResult(r feed.Result, now int64) {
	f.Updated = now
	if !r.NotModified {
		f.Quota = r.Quota
	}
	f.ETag, f.Modified = r.ETag, r.Modified
	f.URLHash = feed.URLKey(f.URL)
	next := max(int64(21600), r.NextCheck)
	f.NextCheck = now + next
	f.RetryAfter = 0
}

func (f *Source) failed(now int64) {
	// A failure extends the existing six-hour cadence instead of creating a
	// tight retry loop. A later success clears the backoff.
	f.RetryAfter = max(f.NextCheck, now+21600)
}

func (s *Service) autoRefresh(v *runtime, id string) {
	s.autoRefreshWith(v, id, feed.FetchConditional)
}

func (s *Service) autoRefreshWith(v *runtime, id string, fetch refreshSource) {
	var f Source
	found := false
	for _, src := range v.c.Sources {
		if src.ID == id {
			f = src
			found = true
		}
	}
	if !found || f.URL == "" {
		return
	}
	result, err := fetch(s.ctx, f.URL, id, f.conditional())
	if err != nil {
		f.failed(time.Now().Unix())
		s.tx.Lock()
		if s.live.Load() == v && s.pending == nil {
			next := merge(v.c, []Source{f})
			if err := s.saveRefresh(v, next, f); err != nil {
				v.rt.log(f.Name+" 下次检查时间保存失败", false)
			}
		}
		s.tx.Unlock()
		v.rt.log(f.Name+" 未更新，下载异常或节点减少超过 25%，已保留原配置", false)
		return
	}
	if result.NotModified {
		f.applyResult(result, time.Now().Unix())
		s.tx.Lock()
		defer s.tx.Unlock()
		if s.live.Load() != v || s.pending != nil || s.ctx.Err() != nil {
			return
		}
		if err := s.saveRefresh(v, merge(v.c, []Source{f}), f); err != nil {
			v.rt.log(f.Name+" 刷新时间保存失败", false)
		} else {
			v.rt.log(f.Name+" 已核对，订阅未变化", true)
		}
		return
	}
	fresh := result.Nodes
	if len(fresh)*4 < len(f.Nodes)*3 {
		f.failed(time.Now().Unix())
		s.tx.Lock()
		if s.live.Load() == v && s.pending == nil {
			if err := s.saveRefresh(v, merge(v.c, []Source{f}), f); err != nil {
				v.rt.log(f.Name+" 下次检查时间保存失败", false)
			}
		}
		s.tx.Unlock()
		v.rt.log(f.Name+" 未更新，下载异常或节点减少超过 25%，已保留原配置", false)
		return
	}
	s.tx.Lock()
	defer s.tx.Unlock()
	if s.live.Load() != v || s.pending != nil || s.ctx.Err() != nil {
		return
	}
	same := sameNodes(f.Nodes, fresh)
	f.applyResult(result, time.Now().Unix())
	f.Nodes = fresh
	next := merge(v.c, []Source{f})
	if same {
		// An upstream 200 with only quota/time changed: keep live health and
		// routing, and publish new metadata without a new generation.
		if err := s.saveRefresh(v, next, f); err != nil {
			v.rt.log(f.Name+" 刷新时间保存失败", false)
		} else {
			v.rt.log(f.Name+" 已检查，节点未变", true)
		}
		return
	}
	before, after := compile(v.c), compile(next)
	for _, g := range next.Groups {
		if len(before.members[g.ID]) > 0 && len(after.members[g.ID]) == 0 {
			v.rt.log("更新将清空 "+g.Name+"，已保留原配置", false)
			return
		}
	}
	if err := s.install(next, true, "apply"); err != nil {
		v.rt.log(f.Name+" 更新未通过，已保留原配置", false)
	} else {
		v.rt.log(f.Name+" 已自动更新", true)
	}
}

// Compare the persisted representation, including credential and TLS changes.
// Numeric YAML fields may be int after parsing and float64 after a restart.
func sameNodes(a, b []feed.Node) bool {
	if len(a) != len(b) {
		return false
	}
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	return err == nil && bytes.Equal(left, right)
}

// Updating quota and timestamps should not interrupt live streams, probes or undo.
func (s *Service) saveRefresh(v *runtime, next config, f Source) error {
	return s.saveRefreshConfig(v, next, []Source{f})
}

func (s *Service) saveRefreshConfig(v *runtime, next config, changes []Source) error {
	next.Revision = rand.Text()
	if err := persist(filepath.Join(s.dir, "smart.json"), next); err != nil {
		return err
	}
	n := *v
	n.c = next
	s.capture.Lock()
	defer s.capture.Unlock()
	v.rt.mu.Lock()
	for _, f := range changes {
		v.rt.plan.sources[f.ID] = f.Quota
	}
	clear(v.rt.cache)
	v.rt.mu.Unlock()
	s.live.Store(&n)
	return nil
}
func merge(c config, changes []Source) config {
	c.Sources = slices.Clone(c.Sources)
	for _, f := range changes {
		i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == f.ID })
		if i >= 0 {
			c.Sources[i] = f
		} else {
			c.Sources = append(c.Sources, f)
		}
	}
	if len(c.Groups) == 0 && len(c.Sources) > 0 {
		c.Groups = []Group{{ID: rand.Text(), Name: "全部线路", Limit: 220, Style: "balance", Auto: true}}
	}
	return c
}

type importLine struct {
	line   int
	source Source
	err    error
}

type importFailure struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

type fetchSource func(context.Context, string, string) ([]feed.Node, feed.Quota, error)

// An invalid first line must not turn the rest of a URL list into local YAML.
// A pasted Clash document, on the other hand, may contain its own web links.
func remoteList(data string) bool {
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "https://") || strings.HasPrefix(line, "http://") {
			return true
		}
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "- ") ||
			strings.HasSuffix(line, ":") || strings.Contains(line, ": ") {
			return false
		}
	}
	return false
}

func subscriptionLines(data string, current []Source) ([]importLine, error) {
	seen := make(map[string]bool, len(current))
	for _, src := range current {
		seen[src.URL] = true
	}
	var rows []importLine
	number := 0
	for line := range strings.SplitSeq(data, "\n") {
		number++
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(rows) >= 8 {
			return nil, errors.New("每批最多导入 8 个订阅")
		}
		row := importLine{line: number}
		if err := feed.ValidateURL(line); err != nil {
			row.err = err
		} else if seen[line] {
			row.err = errors.New("订阅重复，请使用更新按钮")
		} else {
			seen[line] = true
			u, _ := url.Parse(line)
			label := u.Hostname()
			if len(label) > 45 {
				label = "远程订阅"
			}
			row.source = Source{ID: rand.Text(), URL: line, Name: label}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *Service) stage(ctx context.Context, v *runtime, a command) (any, error) {
	return s.stageWithResults(ctx, v, a, feed.FetchConditional)
}

func (s *Service) stageWith(ctx context.Context, v *runtime, a command, fetch fetchSource) (any, error) {
	return s.stageWithResults(ctx, v, a, func(ctx context.Context, raw, id string, prior feed.Conditional) (feed.Result, error) {
		nodes, quota, err := fetch(ctx, raw, id)
		return feed.Result{Nodes: nodes, Quota: quota, NextCheck: 21600}, err
	})
}

func (s *Service) stageWithResults(ctx context.Context, v *runtime, a command, fetch refreshSource) (any, error) {
	// A new attempt always revokes the previous ticket, including when every
	// new line fails. Never let a confirmation apply a stale preview.
	s.pending = nil
	var rows []importLine
	var report feed.Report
	name := strings.TrimSpace(a.Name)
	if a.ID != "" {
		for _, src := range v.c.Sources {
			if src.ID == a.ID && src.URL != "" {
				rows = append(rows, importLine{line: 1, source: src})
			}
		}
		if len(rows) == 0 {
			return nil, errors.New("请选择有效的远程订阅")
		}
	} else if remoteList(a.Data) {
		var err error
		rows, err = subscriptionLines(a.Data, v.c.Sources)
		if err != nil {
			return nil, err
		}
		if len(rows) == 1 && name != "" {
			rows[0].source.Name = name
		}
	} else {
		if name == "" {
			name = "本地导入 " + time.Now().Format("01-02 15:04")
		}
		item := Source{ID: rand.Text(), Name: name}
		var err error
		item.Nodes, report, err = feed.ParseWithReport([]byte(strings.TrimSpace(a.Data)), item.ID)
		if err != nil {
			return nil, err
		}
		rows = []importLine{{line: 1, source: item}}
	}
	var wg sync.WaitGroup
	results := make([]feed.Result, len(rows))
	prior := make([]Source, len(rows))
	metadataOnly := true
	for i := range rows {
		row := &rows[i]
		if row.err == nil && row.source.URL != "" {
			prior[i] = row.source
			wg.Go(func() {
				f := &row.source
				results[i], row.err = fetch(ctx, f.URL, f.ID, prior[i].conditional())
			})
		}
	}
	wg.Wait()
	for i := range rows {
		row := &rows[i]
		if row.err != nil || row.source.URL == "" {
			continue
		}
		f := &row.source
		result := results[i]
		if result.NotModified {
			if len(prior[i].Nodes) == 0 {
				row.err = errors.New("订阅未变化，但本地没有可保留的节点，请重新导入")
				continue
			}
			f.Nodes = prior[i].Nodes
			f.Quota = prior[i].Quota
			f.applyResult(result, time.Now().Unix())
			continue
		}
		if !sameNodes(prior[i].Nodes, result.Nodes) {
			metadataOnly = false
		}
		f.applyResult(result, time.Now().Unix())
		f.Nodes = result.Nodes
	}

	next := v.c
	changes := make([]Source, 0, len(rows))
	failures := make([]importFailure, 0)
	diff := make([]any, 0, len(rows))
	for _, row := range rows {
		f := row.source
		if f.URL == "" {
			f.Updated = time.Now().Unix()
		}
		if row.err == nil {
			// Validate cumulative limits in input order. A large subscription
			// that will not fit must not displace a later, smaller one.
			candidate := merge(next, []Source{f})
			if row.err = candidate.validate(); row.err == nil {
				next = candidate
			}
		}
		if row.err != nil {
			if len(rows) == 1 {
				return nil, row.err
			}
			// The feed package returns public diagnostics, never upstream
			// bodies or URL errors. Reject raw transport details defensively.
			reason := row.err.Error()
			if len(reason) > 384 || strings.ContainsAny(reason, ":/@#?&=\\\r\n") {
				reason = "订阅下载失败，请检查网址或网络"
			}
			failures = append(failures, importFailure{row.line, reason})
			continue
		}
		changes = append(changes, f)
		if f.URL == "" {
			metadataOnly = false
		}
		prev := map[string]bool{}
		for _, src := range v.c.Sources {
			if f.ID == src.ID {
				for _, n := range src.Nodes {
					prev[n.ID] = true
				}
			}
		}
		regions := map[string]int{}
		names := make([]string, 0, len(f.Nodes))
		added := 0
		for _, n := range f.Nodes {
			names = append(names, n.Name)
			if !prev[n.ID] {
				added++
			}
			delete(prev, n.ID)
			regions[n.Region]++
		}
		diff = append(diff, map[string]any{"name": f.Name, "names": names, "regions": regions, "count": len(f.Nodes), "added": added, "removed": len(prev)})
	}
	out := map[string]any{"sources": diff, "failures": failures, "empty": []string{}, "report": report}
	if len(changes) == 0 {
		return out, nil
	}
	p := compile(next)
	empty := []string{}
	for _, g := range next.Groups {
		if len(p.members[g.ID]) == 0 {
			empty = append(empty, g.Name)
		}
	}
	s.pending = &preview{rand.Text(), time.Now().Add(5 * time.Minute), changes, metadataOnly}
	out["ticket"], out["empty"] = s.pending.key, empty
	return out, nil
}
