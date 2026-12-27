package smartclash

import (
	"encoding/json"
	"fmt"
	"slices"
	"smartclash.app/smartclash/feed"
	"smartclash.app/smartclash/gateway"
	"testing"
	"time"
)

func TestRouteLogDetails(t *testing.T) {
	r := newRouter(compile(setupPolicy(2)))
	r.report(gateway.Event{
		Network: "udp", Address: "[240e:960:200:80::26]:443", Source: "tailscale",
		Device: "DemoPC", Node: "0", Duration: 2006 * time.Millisecond,
	})
	r.report(gateway.Event{Network: "tcp", Address: "EXAMPLE.org.:8443", Source: "local", OK: true})
	r.report(gateway.Event{Network: "tcp", Address: "2001:db8::1"})
	r.log("系统事件", true)
	raw, err := json.Marshal(r.events)
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	if err := json.Unmarshal(raw, &events); err != nil || len(events) != 4 {
		t.Fatalf("invalid log: %v %s", err, raw)
	}
	udp, tcp, legacy, system := events[0], events[1], events[2], events[3]
	if udp["network"] != "udp" || udp["site"] != "240e:960:200:80::26" || udp["port"] != 443. ||
		udp["source"] != "tailscale" || udp["device"] != "DemoPC" || udp["ms"] != 2006. {
		t.Error(udp)
	}
	atMS, _ := udp["atMs"].(float64)
	if atMS <= 0 || int64(atMS)/1000 != r.events[0].At {
		t.Error(udp)
	}
	if tcp["network"] != "tcp" || tcp["site"] != "example.org" || tcp["port"] != 8443. ||
		tcp["source"] != "local" || tcp["device"] != nil {
		t.Error(tcp)
	}
	if legacy["site"] != "2001:db8::1" || legacy["port"] != nil || legacy["source"] != nil {
		t.Error(legacy)
	}
	if system["network"] != nil || system["port"] != nil || system["source"] != nil || system["device"] != nil {
		t.Error(system)
	}
}

func setupPolicy(size int) config {
	c := initial(17890)
	src := Source{ID: "first", Name: "A"}
	for i := range size {
		region := "日本"
		if i%2 == 1 {
			region = "美国"
		}
		id := fmt.Sprint(i)
		src.Nodes = append(src.Nodes, feed.Node{ID: id, Name: "node-" + id, Source: src.ID, Region: region, UDP: i%2 == 0, Proxy: map[string]any{}})
	}
	c.Sources = []Source{src}
	c.Groups = []Group{{ID: "jp", Name: "Japan", Auto: true, Regions: []string{"日本"}, Limit: 120, Style: "speed"}, {ID: "us", Name: "US", Auto: true, Regions: []string{"美国"}, Limit: 180, Style: "stable"}}
	return c
}
func TestSelection(t *testing.T) {
	c := setupPolicy(5)
	c.Rules = []Rule{{Site: "example.org", Groups: []string{"us"}}, {Site: "api.example.org", Groups: []string{"jp"}}}
	r := newRouter(compile(c))
	now := time.Now().Unix()
	check := func(host, want string) {
		t.Helper()
		d, _ := r.choose("tcp", host+":443")
		if d.Node != want {
			t.Errorf("route for %s: %+v want %s", host, d, want)
		}
	}
	for i, v := range []int{60, 105, 49, 111, 77} {
		r.sample(fmt.Sprint(i), v, now)
	}
	check("example.org", "1")
	check("other.example.org", "1")
	check("api.example.org", "2")
	check("notexample.org", "2")
	if d, _ := r.choose("udp", "example.org:443"); d.Node != "" {
		t.Fatalf("leaked out of restricted group: %v", d)
	}
	r.report(gateway.Event{Node: "4", Address: "site.test:443", Network: "tcp", OK: true})
	check("site.test", "4")
	r.pinned = memory{"0", now + 120}
	check("site.test", "0")
	r.report(gateway.Event{Node: "0", Address: "site.test:443", Network: "tcp", OK: false})
	check("site.test", "4")
	if d, _ := r.choose("tcp", "site.test:8443"); d.Node != "0" {
		t.Fatal("target port isolation", d)
	}
	check("else.test", "0")
	r.sample("0", 239, now)
	r.sample("0", 235, now)
	check("else.test", "2")
	for _, id := range []string{"2", "4"} {
		r.sample(id, 0, now)
		r.sample(id, 0, now)
	}
	check("site.test", "1")
	r.sample("2", 41, now)
	check("site.test", "1")
	r.sample("2", 41, now)
	check("site.test", "2")
}
func TestMergeExceptions(t *testing.T) {
	c := setupPolicy(6)
	c.Groups[0].Include = []string{"3", "0"}
	c.Groups[0].Exclude = []string{"2"}
	c.Groups = append(c.Groups, Group{ID: "all", Name: "all", Style: "order", Auto: true, Limit: 200})
	p := compile(c)
	if !slices.Equal(p.members["jp"], []string{"3", "0", "4"}) {
		t.Fatal(p.members)
	}
	r := newRouter(p)
	_, ids := r.choose("tcp", "host.example:443")
	if !slices.Equal(ids, []string{"3", "0", "4", "1", "5", "2"}) {
		t.Fatal(ids)
	}
}
func BenchmarkSelect(b *testing.B) {
	c := setupPolicy(2000)
	r := newRouter(compile(c))
	t := time.Now().Unix()
	for i := 0; i < 2000; i++ {
		r.sample(fmt.Sprint(i), 20+i%90, t)
	}
	r.choose("tcp", "test.example:443")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.choose("tcp", "test.example:443")
	}
}
func BenchmarkRebuild(b *testing.B) {
	c := setupPolicy(2000)
	p := compile(c)
	r := newRouter(p)
	for i := 0; i < 2000; i++ {
		r.samples[fmt.Sprint(i)] = health{MS: 65, At: time.Now().Unix(), History: []int{65}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.reset(p)
	}
}

func TestLongGroupAndPin(t *testing.T) {
	c := setupPolicy(2000)
	r := newRouter(compile(c))
	now := time.Now().Unix()
	r.pinned = memory{"1998", now + 90}
	chosen, ids := r.choose("tcp", "example.test:443")
	if chosen.Node != "1998" || len(ids) != 12 || ids[1] != "0" {
		t.Fatal(chosen, ids)
	}
	r.report(gateway.Event{Node: "1998", Address: "example.test:443", Network: "tcp", OK: false})
	if d, _ := r.choose("tcp", "example.test:443"); d.Node != "0" {
		t.Fatal(d)
	}
}
func TestSchedulerAndRecovery(t *testing.T) {
	s := &Service{}
	list := []Source{{ID: "bad", URL: "https://a.invalid"}, {ID: "off", URL: "https://b.invalid", Disabled: true}, {ID: "local"}, {ID: "new", URL: "https://c.invalid", Updated: 99999}, {ID: "ok", URL: "https://d.invalid"}}
	for _, want := range []string{"bad", "ok", "bad", "ok"} {
		if got := s.dueSource(list, 100000); got != want {
			t.Fatal(got, want)
		}
	}
	if s.dueSource(nil, 100000) != "" {
		t.Fatal("empty list")
	}
	v := &runtime{c: initial(17890)}
	if v.needsRecovery() {
		t.Fatal("started disabled proxy")
	}
	v.c.Enabled = true
	if !v.needsRecovery() {
		t.Fatal("missed failed boot")
	}
	v.gw = &gateway.Server{}
	if !v.needsRecovery() {
		t.Fatal("missing core")
	}
	v.c.Preferences.Mode = "direct"
	if v.needsRecovery() {
		t.Fatal("unexpected direct mode restart")
	}
}
func TestMetadataRefresh(t *testing.T) {
	c := setupPolicy(6)
	c.Sources[0].Nodes[0].Proxy["port"] = 443
	s := Open(t.TempDir(), 17890)
	defer s.Close()
	if err := s.install(c, true, "apply"); err != nil {
		t.Fatal(err)
	}
	v := s.live.Load()
	f := v.c.Sources[0]
	g := setupPolicy(6).Sources[0]
	g.Nodes[0].Proxy["port"] = float64(443)
	if !sameNodes(g.Nodes, f.Nodes) {
		t.Fatal("equivalent numeric proxy fields")
	}
	g.Nodes[0].Proxy["password"] = "changed"
	if sameNodes(g.Nodes, f.Nodes) {
		t.Fatal("credential change ignored")
	}
	f.Quota.Used = 99
	f.Updated = 100000
	gen := s.generation.Load()
	if err := s.saveRefresh(v, merge(v.c, []Source{f}), f); err != nil {
		t.Fatal(err)
	}
	n := s.live.Load()
	if n.rt != v.rt || n.rt.plan.sources[f.ID].Used != 99 || v.c.Sources[0].Updated != 0 || s.generation.Load() != gen || n.c.Revision == v.c.Revision || n.rollback {
		t.Fatal("metadata swap")
	}
}

func TestProbeTargetIsolation(t *testing.T) {
	c := setupPolicy(3)
	r := newRouter(compile(c))
	now := time.Now().Unix()
	switchTo := func(target string) {
		c.Preferences.Target = target
		r.reset(compile(c))
	}
	for i := range 15 {
		r.sample("0", 20+i, now)
	}
	r.sampleResult("2", 0, now, "timeout")
	r.sampleResult("2", 0, now, "http_403")
	if old := r.samples["0"]; len(old.History) != 12 || old.History[0] != 23 || old.Median != 32 {
		t.Fatalf("history: %+v", old)
	}
	switchTo("github")
	if len(r.samples) != 0 || len(r.streaks) != 0 {
		t.Fatalf("cross-target leak: %+v", r.samples)
	}
	r.sample("0", 115, now)
	r.sample("2", 40, now)
	if d, _ := r.chooseLocked("tcp", "", now); d.Node != "2" {
		t.Fatalf("github selection: %+v", d)
	}
	switchTo("cloudflare")
	if h := r.samples["0"]; len(h.History) != 12 || h.Median != 32 || h.MS != 34 {
		t.Fatal(h)
	}
	if h := r.samples["2"]; h.Reason != "http_403" || h.Fails != 2 || h.Samples != 2 {
		t.Fatal(h)
	}
	if _, ids := r.chooseLocked("tcp", "", now); slices.Contains(ids, "2") {
		t.Fatalf("failed streak lost after target switch: %v", ids)
	}
	r.sample("2", 40, now)
	if h := r.samples["2"]; h.Reason != "" || h.Fails != 0 || h.Success != 1 {
		t.Fatal(h)
	}
	if _, ids := r.chooseLocked("tcp", "", now); slices.Contains(ids, "2") {
		t.Fatalf("early recovery: %v", ids)
	}
	r.sample("2", 41, now)
	if _, ids := r.chooseLocked("tcp", "", now); !slices.Contains(ids, "2") {
		t.Fatalf("no recovery: %v", ids)
	}
	switchTo("github")
	if h := r.samples["0"]; h.MS != 115 || h.Median != 115 || h.Samples != 1 {
		t.Fatalf("other target changed: %+v", h)
	}
}

func TestProbeManualAvoidAndNodeRemoval(t *testing.T) {
	c := setupPolicy(3)
	r := newRouter(compile(c))
	now := time.Now().Unix()
	setTarget := func(target string) { c.Preferences.Target = target; r.reset(compile(c)) }
	avoid := func(until int64) { h := r.samples["0"]; h.Avoid = until; r.samples["0"] = h; clear(r.cache) }
	r.sample("0", 80, now)
	r.sample("2", 60, now)
	avoid(now + 600)
	setTarget("github")
	if h := r.samples["0"]; h.Avoid != now+600 || h.At != 0 || h.Samples != 0 {
		t.Fatal(h)
	}
	r.sample("0", 30, now)
	if _, ids := r.chooseLocked("tcp", "", now); slices.Contains(ids, "0") {
		t.Fatal("avoid lost during target change")
	}
	setTarget("google")
	avoid(now)
	setTarget("cloudflare")
	if h := r.samples["0"]; h.MS != 80 || h.Avoid > now {
		t.Fatalf("old avoid resurrected: %+v", h)
	}
	setTarget("github")
	if _, ids := r.chooseLocked("tcp", "", now); !slices.Contains(ids, "0") {
		t.Fatal("manual resume was lost")
	}
	avoid(now + 60)
	r.pinned = memory{"0", now + 60}
	c.Sources[0].Nodes = c.Sources[0].Nodes[1:]
	setTarget("microsoft")
	if r.pinned.id != "" {
		t.Fatal("removed pin")
	}
	for target, stats := range r.byTarget {
		if _, ok := stats["0"]; ok {
			t.Fatalf("removed node retained in %s", target)
		}
	}
	c.Sources = setupPolicy(3).Sources
	setTarget("cloudflare")
	if _, ok := r.samples["0"]; ok {
		t.Fatal("restoring removed node resurrected history")
	}
	if r.samples["2"].MS != 60 {
		t.Fatal("unrelated node was pruned")
	}
}

func TestProbeExpirationAndSnapshot(t *testing.T) {
	c := setupPolicy(3)
	r := newRouter(compile(c))
	now := time.Now().Unix()
	old := now - r.plan.freshness()
	r.sample("0", 0, old)
	r.sample("0", 0, old)
	if _, ids := r.chooseLocked("tcp", "", now); slices.Contains(ids, "0") {
		t.Fatal("fresh block lost")
	}
	if _, ids := r.chooseLocked("tcp", "", now+1); !slices.Contains(ids, "0") {
		t.Fatal("expired block persisted in cache")
	}
	r.sample("0", 31, now+1)
	if h := r.samples["0"]; h.Median != 31 || h.Fails != 0 || h.Samples != 1 {
		t.Fatalf("stale failures counted: %+v", h)
	}
	if r.streaks[routeKey{"jp", "0"}].blocked {
		t.Fatal("expired streak persisted")
	}
	r.sample("2", 500, old-1)
	c.Preferences.Target = "google"
	r.reset(compile(c))
	c.Preferences.Target = "cloudflare"
	r.reset(compile(c))
	if _, ok := r.samples["2"]; ok {
		t.Fatal("expired target history revived")
	}
	view := r.samples["0"]
	r.sample("0", 5000, old)
	if r.samples["0"].Samples != 1 {
		t.Fatal("out-of-order result overwrote newer data")
	}
	for i := range 20 {
		r.sample("0", 50+i, now+1)
	}
	if !slices.Equal(view.History, []int{31}) {
		t.Fatalf("previous snapshot was mutated: %+v", view)
	}
}

func TestRobustRankingAndRawThresholds(t *testing.T) {
	for _, style := range []string{"speed", "balance", "stable", "cost"} {
		t.Run(style, func(t *testing.T) {
			c := setupPolicy(3)
			c.Groups[0].Style = style
			r := newRouter(compile(c))
			now := time.Now().Unix()
			for _, ms := range []int{22, 23, 24, 21, 4900} {
				r.sample("0", ms, now)
				r.sample("2", 80, now)
			}
			if h := r.samples["0"]; h.Median != 23 || h.MS != 4900 || h.Jitter != 1 {
				t.Fatalf("not robust to isolated spike: %+v", h)
			}
			if d, _ := r.chooseLocked("tcp", "", now); d.Node != "0" {
				t.Fatalf("single spike dominated %s: %+v", style, d)
			}
			r.sample("0", 900, now)
			if d, ids := r.chooseLocked("tcp", "", now); d.Node != "2" || slices.Contains(ids, "0") {
				t.Fatalf("raw limit ignored: %+v %v", d, ids)
			}
			r.sample("0", 30, now)
			if _, ids := r.chooseLocked("tcp", "", now); slices.Contains(ids, "0") {
				t.Fatal("unblocked after only one round")
			}
			r.sample("0", 31, now)
			if d, _ := r.chooseLocked("tcp", "", now); d.Node != "0" {
				t.Fatalf("recovery failed: %+v", d)
			}
		})
	}
}

func TestProbeWindowExcludesFailures(t *testing.T) {
	r := newRouter(compile(setupPolicy(1)))
	now := time.Now().Unix()
	for _, ms := range []int{200, 150, 23, 25, 26, 0, 21, 30, 0} {
		r.sampleResult("0", ms, now, "dns")
	}
	h := r.samples["0"]
	if h.Success != 7 || h.Samples != 9 || h.Median != 25 || h.Jitter != 2 || h.Fails != 1 || h.Reason != "dns" || h.MS != 30 {
		t.Fatal(h)
	}
	for range 12 {
		r.sampleResult("0", 0, now, "timeout")
	}
	h = r.samples["0"]
	if h.Success != 0 || h.Samples != 12 || h.Median != 0 || h.MS != 0 || h.Jitter != 0 || h.Reason != "timeout" {
		t.Fatal(h)
	}
}
