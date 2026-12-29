package smartclash

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"smartclash.app/smartclash/gateway"
)

// A large synthetic subscription, without opening sockets or starting the core.
func dashboardFixture() *Service {
	c := setupPolicy(2000)
	c.Revision = "fixture"
	r := newRouter(compile(c))
	now := time.Now().Unix()
	for i := range 2000 {
		r.sample(strconv.Itoa(i), 20+(i*37)%90, now)
	}
	for range 159 {
		r.log("fixture", true)
	}
	s := &Service{}
	s.live.Store(&runtime{c: c, rt: r})
	return s
}

func BenchmarkDashboard(b *testing.B) {
	s := dashboardFixture()
	req := viewRequest{light: true, scope: "groups", delta: true}
	first := s.snapshotView(req).(map[string]any)
	req.since = first["stamp"].(string)
	req.knownHealth = first["healthStamp"].(string)
	req.patch = true
	b.Run("Idle", func(b *testing.B) {
		for b.Loop() {
			s.snapshotView(req)
		}
	})
	b.Run("PeriodicRanking", func(b *testing.B) {
		r := dashboardFixture().live.Load().rt
		// Repeat a one-minute window: one probe followed by 20 lookups
		// three seconds apart. Both versions pay for the mandatory re-sort.
		start := time.Now().Unix()
		tick := 0
		for b.Loop() {
			if tick == 0 {
				r.sample("0", 42, start)
			}
			r.ranks(r.plan.groups[0], false, start+int64(tick)*3)
			tick = (tick + 1) % 20
		}
	})
	b.Run("FullJSON", func(b *testing.B) {
		if _, err := json.Marshal(s.snapshot(false, "")); err != nil {
			b.Fatal(err)
		}
		for b.Loop() {
			if _, err := json.Marshal(s.snapshot(false, "")); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkRuleLookup(b *testing.B) {
	c := setupPolicy(2)
	for i := range 100 {
		c.Rules = append(c.Rules, Rule{Site: "site" + strconv.Itoa(i) + ".example", Groups: []string{"us"}})
	}
	p := compile(c)
	for b.Loop() {
		if _, site := p.orderFor("www.site99.example"); site != "site99.example" {
			b.Fatal(site)
		}
	}
}

func TestDashboardPayloadAndRecovery(t *testing.T) {
	s := dashboardFixture()
	r := s.live.Load().rt
	full, _ := viewData(t, s, "?")
	value := func(key string) string {
		var v string
		if err := json.Unmarshal(full[key], &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	health := value("healthStamp")
	cursor := "&epoch=" + value("eventsEpoch") + "&after=" + string(full["eventsNext"])
	group := "?live=1&scope=groups&delta=1&health=" + health
	desktop := "?live=1&scope=desktop&delta=1&patch=1&health=" + health + cursor
	r.report(gateway.Event{Address: "example.org:443", Network: "tcp", Source: "local", OK: true})
	_, regular := viewData(t, s, "?live=1")
	_, native := viewData(t, s, "?since="+value("stamp"))
	nodes, groupBytes := viewData(t, s, group+"&patch=1")
	logs, traceBytes := viewData(t, s, "?live=1&scope=trace&delta=1"+cursor)
	desk, deskBytes := viewData(t, s, desktop)
	if nodes["events"] != nil || nodes["samples"] != nil || string(nodes["direct"]) != "1" || desk["sources"] != nil || desk["samples"] != nil || string(desk["events"]) != string(logs["events"]) {
		t.Fatal("connection included unrelated data or lost counters/events")
	}
	var entries []logEntry
	if err := json.Unmarshal(desk["events"], &entries); err != nil || len(entries) != 1 || entries[0].Site != "example.org" {
		t.Fatal("lost desktop event")
	}
	r.sample("15", 43, time.Now().Unix())
	r.sampleResult("15", 0, time.Now().Unix(), "timeout")
	all, oldProbe := viewData(t, s, group)
	patch, newProbe := viewData(t, s, group+"&patch=1")
	changed := mustSamples(t, patch["sampleChanges"])
	if len(changed) != 1 || changed["15"].Failure != "请求超时" || changed["15"].Samples != 3 || patch["samples"] != nil || string(patch["good"]) != string(all["good"]) || len(mustSamples(t, all["samples"])) != 2000 {
		t.Fatal("patch did not match full health or leaked into legacy API")
	}
	t.Logf("bytes live=%d native=%d groups=%d trace=%d desktop=%d fullProbe=%d patch=%d", regular, native, groupBytes, traceBytes, deskBytes, oldProbe, newProbe)
	if groupBytes >= regular/20 || traceBytes >= regular/20 || deskBytes >= native/20 || newProbe >= oldProbe/20 {
		t.Fatal("delta payload regression")
	}
	for _, bad := range []string{"wrong.0.0", r.epoch + ".0.bad.deadline", r.epoch + ".zzzzzz.0"} {
		if _, ok := r.sampleChanges(bad); ok {
			t.Fatalf("accepted invalid cursor %q", bad)
		}
	}
	for range len(r.changedNodes) - 2 {
		r.sample("22", 55, time.Now().Unix())
	}
	if changes, ok := r.sampleChanges(health); !ok || len(changes) != 2 {
		t.Fatal("journal boundary lost updates")
	}
	r.sample("22", 53, time.Now().Unix())
	overrun, _ := viewData(t, s, desktop)
	if overrun["samples"] == nil || overrun["sampleChanges"] != nil {
		t.Fatal("missing replacement on overrun")
	}
	var latest string
	if err := json.Unmarshal(overrun["healthStamp"], &latest); err != nil {
		t.Fatal(err)
	}
	r.reset(compile(setupPolicy(5)))
	if _, ok := r.sampleChanges(latest); ok {
		t.Fatal("old membership survived reset")
	}
}

func TestDashboardTimersAndOverlappingGroups(t *testing.T) {
	c := setupPolicy(4)
	c.Groups = append(c.Groups, Group{ID: "overlap", Include: []string{"0", "2"}, Limit: 190, Style: "speed"})
	r := newRouter(compile(c))
	now := time.Now().Unix()
	ttl := r.plan.freshness()
	if r.expiry(now) != 0 {
		t.Fatal("empty schedule")
	}
	r.sample("0", 60, now)
	r.sample("2", 33, now)
	for _, g := range c.Groups {
		for _, udp := range []bool{false, true} {
			r.ranks(g, udp, now)
		}
	}
	if r.expiry(now) != now+ttl+1 {
		t.Fatal("new sample missing")
	}
	r.sample("0", 55, now+1)
	if len(r.cache) != 2 || r.cache[orderKey{"us", false}].rows == nil {
		t.Fatal("wrong scope of rank invalidation")
	}
	r.pinned = memory{"0", now + 3}
	r.noteHealthChange("")
	h := r.samples["2"]
	h.Avoid = now + 8
	r.samples["2"] = h
	r.invalidateNode("2")
	r.noteHealthChange("2")
	for _, tc := range []struct {
		offset, deadline int64
		good             int
	}{{0, 3, 1}, {3, 8, 1}, {8, ttl + 1, 2}, {ttl + 1, ttl + 2, 1}, {ttl + 2, 0, 0}, {1, 3, 1}} {
		want := tc.deadline
		if want != 0 {
			want += now
		}
		if got := r.expiry(now + tc.offset); got != want {
			t.Errorf("expiry at %d got %d want %d", tc.offset, got, want)
		}
		for _, udp := range []bool{true, false} {
			if got := r.ranking(c.Groups[0], udp, now+tc.offset).good; got != tc.good {
				t.Errorf("good at %d got %d want %d", tc.offset, got, tc.good)
			}
		}
	}
}

func TestPolicySuffixIndex(t *testing.T) {
	c := setupPolicy(2)
	c.Rules = []Rule{{Site: "example.org", Groups: []string{"jp"}}, {Site: "api.example.org", Groups: []string{"us"}}, {Site: "2001:db8::1", Groups: []string{"jp"}}}
	p := compile(c)
	for host, want := range map[string]string{"": "", "example.org": "example.org", "x.api.example.org": "api.example.org", "notexample.org": "", "notapi.example.org": "example.org", "2001:db8::1": "2001:db8::1"} {
		if _, got := p.orderFor(host); got != want {
			t.Errorf("%s matched %s, want %s", host, got, want)
		}
	}
}

func TestDesktopClientResync(t *testing.T) {
	s := dashboardFixture()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMARTCLASH_MIHOMO", t.TempDir()+"/missing")
	raw := s.snapshot(false, "").(map[string]any)
	req := viewRequest{light: true, delta: true, patch: true, scope: "desktop", revision: "fixture", knownHealth: raw["healthStamp"].(string), epoch: raw["eventsEpoch"].(string), after: raw["eventsNext"].(uint64)}
	before := s.snapshotView(req).(map[string]any)
	if before["core"] != false {
		t.Fatal("unexpected core")
	}
	req.since = before["stamp"].(string)
	t.Setenv("SMARTCLASH_MIHOMO", exe)
	after := s.snapshotView(req).(map[string]any)
	if after["core"] != true || after["stamp"] == req.since {
		t.Fatal("missed core installation")
	}
	req.since = after["stamp"].(string)
	req.knownHealth = "invalid"
	if broken := s.snapshotView(req).(map[string]any); broken["samples"] == nil {
		t.Fatal("bad health stamp hidden by since")
	}
	req.revision = "other"
	resync := s.snapshotView(req).(map[string]any)
	if resync["sources"] == nil || resync["groups"] == nil || resync["members"] == nil || resync["eventsReset"] != true || resync["sampleChanges"] != nil {
		t.Fatal("missing complete snapshot after edit")
	}
}
