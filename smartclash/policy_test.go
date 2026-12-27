package smartclash

import (
	"fmt"
	"smartclash.app/smartclash/feed"
	"smartclash.app/smartclash/gateway"
	"slices"
	"testing"
	"time"
)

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
