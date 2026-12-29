package smartclash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"smartclash.app/smartclash/gateway"
)

func lowTestService(t *testing.T, interval int) (*Service, *runtime) {
	t.Helper()
	c := setupPolicy(8)
	c.Preferences.LowBandwidth = true
	c.Preferences.Interval = interval
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	v := &runtime{c: c, rt: newRouter(compile(c))}
	return s, v
}

func BenchmarkLowBandwidthBatch(b *testing.B) {
	c := setupPolicy(512)
	c.Preferences.LowBandwidth = true
	v := &runtime{c: c, rt: newRouter(compile(c))}
	now := time.Now().Unix()
	for i := range 1024 {
		v.rt.passive[fmt.Sprint(i)] = passiveEvidence{node: fmt.Sprint(i % 20), successAt: now}
	}
	s := &Service{}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if len(s.rotateLowBandwidth(v, now)) != 2 {
			b.Fatal("unexpected probe budget")
		}
	}
}

func TestLowBandwidthCadenceAndBoundaries(t *testing.T) {
	s, v := lowTestService(t, 60)
	v.rt.report(gateway.Event{Network: "tcp", Address: "first.example:443", Node: "0", Source: "local", OK: true})
	now := time.Unix(v.rt.activityAt, 0)
	ids, gap := s.nextBatch(v, now)
	if len(ids) != 2 || gap != 5*time.Minute || ids[0] != "0" {
		t.Fatalf("active low bandwidth batch invalid: %v %v", ids, gap)
	}
	s.nextProbe = now.Add(gap)
	ids, gap = s.nextBatch(v, now.Add(gap))
	if len(ids) != 2 || gap != 5*time.Minute || ids[0] != "0" {
		t.Fatalf("active next round invalid: %v", ids)
	}
	if ids, _ := s.nextBatch(v, now.Add(3*gap)); len(ids) != 0 {
		t.Fatalf("idle round made a probe: %v", ids)
	}
	v.rt.report(gateway.Event{Network: "tcp", Address: "fresh.example:443", Node: "0", Source: "local", OK: true, Duration: time.Second})
	ids, _ = s.nextBatch(v, time.Now())
	if len(ids) != 2 || ids[0] != "0" || len(v.rt.passive) != 2 {
		t.Fatalf("recent traffic should choose one observed and one fallback candidate: %v", ids)
	}
	// Past the activity window, the same evidence is stale.
	ids, _ = s.nextBatch(v, now.Add(9*gap))
	if len(ids) != 0 {
		t.Fatalf("stale traffic triggered a probe: %v", ids)
	}
	// A local failure must not turn a stale successful sample into evidence.
	v.rt.report(gateway.Event{Network: "tcp", Address: "fresh.example:443", Node: "0", Source: "local", OK: false})
	if ids, _ := s.nextBatch(v, time.Now()); len(ids) != 2 {
		t.Fatalf("active failure invalidated fallback selection: %v", ids)
	}
	// Forwarded management traffic is not evidence that the local user is busy.
	before := v.rt.activityAt
	v.rt.report(gateway.Event{Network: "tcp", Address: "local.example:443", Node: "1", Source: "tailscale", OK: true, Duration: time.Second})
	if ids, _ = s.nextBatch(v, now.Add(10*gap)); len(ids) != 0 {
		t.Fatalf("management request started probing: %v", ids)
	}
	if r := v.rt; r.activityAt != before {
		t.Fatalf("forwarded management request changed local activity: %d", r.activityAt)
	}
}

func TestLowBandwidthEvidenceDoesNotChangeHealth(t *testing.T) {
	s, v := lowTestService(t, 15)

	r := v.rt
	r.report(gateway.Event{Network: "tcp", Address: "site.example:443", Node: "0", Source: "local", OK: true, Duration: 30 * time.Millisecond})
	if ids, _ := s.nextBatch(v, time.Now()); len(ids) != 2 || ids[0] != "0" {
		t.Fatal(ids)
	}
	if h, ok := r.samples["0"]; ok {
		t.Fatalf("business traffic forged a probe sample: %+v", h)
	}
	r.report(gateway.Event{Network: "tcp", Address: "site.example:443", Node: "0", Source: "local", OK: false})
	if ids, _ := s.nextBatch(v, time.Now()); len(ids) != 2 || ids[0] != "0" {
		// The already selected primary stays a retry candidate. Failure is
		// never allowed to make a passive route a new positive preference.
		t.Fatalf("failure changed the probe order: %v", ids)
	}
	// A success after a safe retry is not a diagnostic result. Its fallback is
	// not allowed to override the failed observed route during the short retry
	// guard window.
	r.report(gateway.Event{Network: "tcp", Address: "site.example:443", Node: "1", Source: "local", OK: true, Duration: 20 * time.Millisecond})
	if ids, _ := s.nextBatch(v, time.Now()); len(ids) > 2 {
		t.Fatalf("batch grew: %v", ids)
	}
	r.report(gateway.Event{Network: "tcp", Address: "other.example:443", Node: "2", Source: "local", OK: true, Duration: 20 * time.Millisecond})
	if ids, _ := s.nextBatch(v, time.Now()); len(ids) != 2 {
		t.Fatalf("independent working route invalidated batch: %v", ids)
	}
	if r.plan.p.Sticky && len(r.sites) == 0 {
		t.Fatal("existing site memory stopped recording")
	}
	if r.plan.p.Rounds != 2 || r.streaks[routeKey{"jp", "0"}].blocked {
		t.Fatal("passive result changed existing streak behavior")
	}
}

func TestLowBandwidthProbeRotation(t *testing.T) {
	s, v := lowTestService(t, 60)
	r := v.rt
	now := time.Now().Unix()
	r.samples["5"] = health{Avoid: now + 600}
	r.passive["busy"] = passiveEvidence{node: "2", successAt: now}
	seen := map[string]bool{}
	for range 12 {
		batch := s.rotateLowBandwidth(v, now)
		if len(batch) != 2 || batch[0] != "2" || batch[1] == "5" || batch[1] == "2" {
			t.Fatalf("bad primary or backup: %v", batch)
		}
		seen[batch[1]] = true
	}
	if len(seen) != 6 {
		t.Fatalf("backup starvation: %v", seen)
	}
	// Neither a forward nor an old failed request should permanently affect
	// the next batch, even if events arrive in different clock seconds.
	r.activityAt = now - 600
	r.report(gateway.Event{Source: "tailscale", Address: "site.example:443", OK: true})
	if r.active(time.Now()) {
		t.Fatal("forward triggered local activity")
	}
	r.passive["tcp|site.example:443"] = passiveEvidence{failedAt: now - 60}
	r.report(gateway.Event{Network: "tcp", Address: "site.example:443", Node: "3", OK: true})
	if r.passive["tcp|site.example:443"].node != "3" {
		t.Fatal("failure never aged out")
	}
}

func TestLowBandwidthFreshnessAndNormalMode(t *testing.T) {
	c := setupPolicy(5)
	c.Preferences.LowBandwidth = true
	if got := compile(c).freshness(); got != 1800 {
		t.Fatalf("low bandwidth freshness %d", got)
	}
	c.Preferences.Interval = 600
	if got := compile(c).freshness(); got != 3600 {
		t.Fatalf("longer interval freshness %d", got)
	}
	c.Preferences.Interval = 15
	if got := compile(c).freshness(); got != 1800 {
		t.Fatalf("lower interval freshness %d", got)
	}
	c.Preferences.LowBandwidth = false
	if got := compile(c).freshness(); got != 180 {
		t.Fatalf("normal mode freshness changed: %d", got)
	}
	ids := (&Service{}).rotate(&runtime{c: c, rt: newRouter(compile(c))})
	if len(ids) > 16 || len(ids) == 0 {
		t.Fatalf("normal batch changed: %v", ids)
	}
}

func TestLowBandwidthSerialProbeAndManualOverride(t *testing.T) {
	// Replace only the external binary path in this test process. No process
	// can be launched while the binary is unresolved, so this test is offline.
	t.Setenv("SMARTCLASH_MIHOMO", t.TempDir()+"/missing-mihomo")
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual=%v", manual), func(t *testing.T) {
			s, v := lowTestService(t, 60)
			s.ctx = context.Background()
			// A nil core verifies admission and generation without starting
			// a process or making any real network probe.
			ids := []string{"0", "1", "2", "3", "4", "5"}
			if err := s.test(v, ids, manual); err != nil {
				t.Fatal(err)
			}
			want := map[bool]int{false: 1, true: 4}[manual]
			if got := probeWorkers(len(ids), manual, v.c.Preferences.LowBandwidth); got != want {
				t.Fatal(got, want)
			}
			s.stop.Wait()
			if s.testing.Load() {
				t.Fatal("probe did not finish")
			}
		})
	}
}

func TestLowBandwidthDoesNotAccumulateOverdueTicks(t *testing.T) {
	s, v := lowTestService(t, 60)
	now := time.Now()
	if ids, gap := s.nextBatch(v, now); len(ids) != 0 || gap != 5*time.Minute {
		t.Fatal(gap)
	}
	v.rt.report(gateway.Event{Network: "tcp", Address: "example.org:443", Node: "0", Source: "local", OK: true})
	first, gap := s.nextBatch(v, now.Add(3*time.Minute))
	if len(first) != 2 || gap != 5*time.Minute {
		t.Fatal(first, gap)
	}
	if second, _ := s.nextBatch(v, now.Add(3*time.Minute)); len(second) != 2 {
		t.Fatalf("the next permitted round was blocked: %v", second)
	}
}

func TestLowBandwidthPreferenceCompatibility(t *testing.T) {
	c := initial(17890)
	if c.Preferences.LowBandwidth {
		t.Fatal("default mode must remain unchanged")
	}
	c.Preferences.LowBandwidth = true
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var restored config
	if err := json.Unmarshal(raw, &restored); err != nil || !restored.Preferences.LowBandwidth {
		t.Fatalf("preference did not round trip: %s %v", raw, err)
	}
	// Existing files omit this field and must stay valid and disabled.
	legacy := initial(17890)
	legacy.Preferences.LowBandwidth = false
	old, _ := json.Marshal(legacy)
	old = bytes.ReplaceAll(old, []byte(`,"lowBandwidth":false,"realDNS":false`), nil)
	if bytes.Contains(old, []byte("lowBandwidth")) {
		t.Fatal("expected legacy config without new fields")
	}
	restored = config{}
	if err := json.Unmarshal(old, &restored); err != nil || restored.validate() != nil || restored.Preferences.LowBandwidth {
		t.Fatalf("legacy settings rejected: %v", err)
	}
	c.Preferences.Interval = 15
	if got := lowBandwidthGap(c.Preferences); got != 5*time.Minute {
		t.Fatalf("weak network interval not floored: %v", got)
	}
	c.Preferences.LowBandwidth = false
	if got := time.Duration(c.Preferences.Interval) * time.Second; got != 15*time.Second {
		t.Fatalf("normal mode interval was changed: %v", got)
	}
}
