package smartclash

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"smartclash.app/smartclash/gateway"
)

func viewData(t *testing.T, s *Service, query string) (map[string]json.RawMessage, int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
	}
	if apiLeaks(w.Body.Bytes()) {
		t.Fatalf("%s: private field leaked", query)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out, w.Body.Len()
}

// All data is synthetic. These tests never start the core or access a network.
func TestScopedSnapshotsAndLogCursors(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "synthetic")
	r := s.live.Load().rt
	r.report(gateway.Event{Network: "tcp", Address: "synthetic.example:443", Source: "local", Reason: "直连成功", OK: true})
	full, fullSize := viewData(t, s, "?scope=all")
	if full["groups"] == nil || full["sources"] == nil || full["events"] == nil || full["members"] == nil {
		t.Fatal("legacy all view lost fields")
	}
	trace, traceSize := viewData(t, s, "?live=1&scope=trace&delta=1&after=0")
	if trace["events"] == nil || trace["samples"] != nil || trace["sources"] != nil || trace["groups"] != nil || trace["members"] != nil {
		t.Fatal("trace view included unrelated or missing data")
	}
	if traceSize >= fullSize {
		t.Fatalf("trace response was not smaller: %d vs %d", traceSize, fullSize)
	}
	var events []logEntry
	if err := json.Unmarshal(trace["events"], &events); err != nil || len(events) != 2 || events[0].Seq == 0 {
		t.Fatalf("bad event sequence: %v %s", err, trace["events"])
	}
	last := events[len(events)-1].Seq
	var next uint64
	if err := json.Unmarshal(trace["eventsNext"], &next); err != nil || next != last {
		t.Fatalf("cursor lost: %s", trace["eventsNext"])
	}
	// A change unrelated to this view must not cause repeated event history.
	s.recordProbe(s.live.Load(), s.generation.Load(), st.Sources[0].Nodes[0].ID, 37*time.Millisecond, nil)
	r.report(gateway.Event{Network: "tcp", Address: "synthetic.example:443", Source: "local", Reason: "直连成功", OK: true})
	step, _ := viewData(t, s, "?live=1&scope=trace&delta=1&after="+strconv.FormatUint(last, 10))
	var nextEvents []logEntry
	if err := json.Unmarshal(step["events"], &nextEvents); err != nil {
		t.Fatal(err)
	}
	if len(nextEvents) != 1 || nextEvents[0].Seq <= last || nextEvents[0].Seq != events[len(events)-1].Seq+2 {
		t.Fatalf("unexpected delta %+v", nextEvents)
	}
	// A no-log update must still carry changed counters, rather than being
	// hidden behind an unchanged response just because the log did not grow.
	r.direct += 2
	counts, _ := viewData(t, s, "?live=1&scope=trace&delta=1&after="+strconv.FormatUint(nextEvents[0].Seq, 10))
	var direct uint64
	if err := json.Unmarshal(counts["direct"], &direct); err != nil || direct != r.direct || counts["events"] == nil {
		t.Fatalf("counters were lost on an empty log delta: %v %s", err, counts["direct"])
	}
	// Wait for an unrelated probe to change the router stamp, then poll the
	// trace view at the current cursor. It must stay small and contain no old
	// events even though the global stamp changed.
	noEvents, smallSize := viewData(t, s, "?live=1&scope=trace&delta=1&after="+strconv.FormatUint(nextEvents[0].Seq, 10))
	if len(noEvents["events"]) > 2 || smallSize > traceSize {
		t.Fatalf("unchanged trace was not compact: %d vs %d", smallSize, traceSize)
	}
	// A long gap or server restart invalidates the client's sequence. The
	// server must explicitly replace the bounded log instead of splicing it.
	for range 180 {
		r.report(gateway.Event{Network: "tcp", Address: "synthetic.example:443", Source: "local", Reason: "直连成功", OK: true})
	}
	reset, _ := viewData(t, s, "?live=1&scope=trace&delta=1&after="+strconv.FormatUint(last, 10))
	var flag bool
	if err := json.Unmarshal(reset["eventsReset"], &flag); err != nil || !flag {
		t.Fatalf("missing reset on eviction: %s", reset["eventsReset"])
	}
	var replaced []logEntry
	if err := json.Unmarshal(reset["events"], &replaced); err != nil || len(replaced) < 128 || len(replaced) > 160 || replaced[0].Seq == 0 {
		t.Fatalf("bounded replacement log: %v %d", err, len(replaced))
	}
	if replaced[0].Seq <= last {
		t.Fatalf("replacement still began at or before the old cursor: %d <= %d", replaced[0].Seq, last)
	}
	for i := 1; i < len(replaced); i++ {
		if replaced[i].Seq <= replaced[i-1].Seq {
			t.Fatalf("replacement sequence not ordered: %d then %d", replaced[i-1].Seq, replaced[i].Seq)
		}
	}
	// Static pages never expose log entries, samples or unrelated sources.
	settings, _ := viewData(t, s, "?live=1&scope=settings")
	if settings["preferences"] == nil || settings["events"] != nil || settings["samples"] != nil || settings["sources"] != nil {
		t.Fatal("settings view has unexpected fields")
	}
	// Legacy all/live responses retain good counts for old clients.
	legacy, _ := viewData(t, s, "?live=1")
	if legacy["good"] == nil || legacy["samples"] == nil {
		t.Fatal("legacy live response lost good counts")
	}
	groups, _ := viewData(t, s, "?live=1&scope=groups&delta=1&after=0")
	if groups["members"] == nil || groups["events"] != nil || groups["groups"] != nil || groups["sources"] != nil || groups["preferences"] != nil {
		t.Fatal("groups view has unexpected fields")
	}
	if h := mustSamples(t, groups["samples"])[st.Sources[0].Nodes[0].ID]; len(h.History) != 1 {
		t.Fatal("initial history was lost")
	}
	var healthStamp string
	if err := json.Unmarshal(groups["healthStamp"], &healthStamp); err != nil || healthStamp == "" {
		t.Fatal("missing health version")
	}
	r.report(gateway.Event{Source: "local", Network: "tcp", Address: "site.example:443", OK: true})
	cached, _ := viewData(t, s, "?live=1&scope=groups&delta=1&health="+url.QueryEscape(healthStamp))
	if cached["samples"] != nil || cached["members"] != nil || cached["good"] != nil || cached["direct"] == nil {
		t.Fatal("traffic resent static node data or missed counters")
	}
	r.sample(st.Sources[0].Nodes[0].ID, 49, time.Now().Unix())
	changed, _ := viewData(t, s, "?live=1&scope=groups&delta=1&health="+url.QueryEscape(healthStamp))
	if changed["samples"] == nil || changed["good"] == nil {
		t.Fatal("new probe did not refresh samples")
	}
	// A cached stamp for one page must not suppress the first response for a
	// different page. Likewise, a cursor from another router generation must
	// trigger an explicit replacement even when its numeric value is in range.
	var stamp string
	if err := json.Unmarshal(groups["stamp"], &stamp); err != nil {
		t.Fatal(err)
	}
	other, _ := viewData(t, s, "?live=1&scope=settings&delta=1&since="+url.QueryEscape(stamp))
	if other["stamp"] == nil || other["preferences"] != nil {
		t.Fatal("scope switch was suppressed by another page stamp")
	}
	foreign, _ := viewData(t, s, "?live=1&scope=trace&delta=1&epoch=foreign&after="+strconv.FormatUint(nextEvents[0].Seq, 10))
	if err := json.Unmarshal(foreign["eventsReset"], &flag); err != nil || !flag {
		t.Fatalf("foreign epoch did not reset: %v %s", err, foreign["eventsReset"])
	}
	future, _ := viewData(t, s, "?live=1&scope=trace&delta=1&after="+strconv.FormatUint(nextEvents[0].Seq+100000, 10))
	if err := json.Unmarshal(future["eventsReset"], &flag); err != nil || !flag {
		t.Fatalf("future cursor did not reset: %v %s", err, future["eventsReset"])
	}
	oldEpoch := r.epoch
	apiEdit(t, s, st, command{Op: "clear"})
	empty, _ := viewData(t, s, "?live=1&scope=trace&delta=1&epoch="+oldEpoch+"&after=1")
	if string(empty["eventsReset"]) != "true" || string(empty["eventsNext"]) != "0" || r.epoch == oldEpoch {
		t.Fatal("clear failed to reset client cursor")
	}
	if err := json.Unmarshal(groups["good"], &map[string]int{}); err != nil {
		t.Fatal("groups view lost good counts")
	}
}

func mustSamples(t *testing.T, raw json.RawMessage) map[string]sampleView {
	t.Helper()
	var samples map[string]sampleView
	if err := json.Unmarshal(raw, &samples); err != nil {
		t.Fatal(err)
	}
	return samples
}

func TestLowBandwidthPreferenceRoundTrip(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	if st.Preferences.LowBandwidth {
		t.Fatal("new configurations must preserve full-speed defaults")
	}
	p := st.Preferences
	p.Interval, p.LowBandwidth = 15, true
	next := apiEdit(t, s, st, command{Op: "settings", Preferences: p})
	if !next.Preferences.LowBandwidth || next.Preferences.Interval < 300 {
		t.Fatalf("low-bandwidth validation not applied: %+v", next.Preferences)
	}
	// The independent real-DNS option must remain selectable in normal mode
	// and survive a round trip without being coupled to low-bandwidth mode.
	next.Preferences.LowBandwidth = false
	next.Preferences.RealDNS = true
	next.Preferences.Interval = 15
	next = apiEdit(t, s, next, command{Op: "settings", Preferences: next.Preferences})
	if next.Preferences.LowBandwidth || !next.Preferences.RealDNS || next.Preferences.Interval != 15 {
		t.Fatalf("real-DNS preference changed unexpectedly: %+v", next.Preferences)
	}
	apiRequest(t, s, "GET", "?live=1&after=bad", nil, 400, nil)
	apiRequest(t, s, "GET", "?live=1&scope=unknown&delta=1", nil, 200, nil)
}

// Measure the actual encoded responses for one additional connection after
// an initial full load. No controller, network or user data is involved.
func TestLiveViewPayloadBudget(t *testing.T) {
	c := setupPolicy(512)
	r := newRouter(compile(c))
	s := &Service{}
	s.live.Store(&runtime{c: c, rt: r})
	for i := range 512 {
		r.sample(fmt.Sprint(i), 40+i%80, time.Now().Unix())
	}
	for range 128 {
		r.report(gateway.Event{Address: "example.org:443", Network: "tcp", Source: "local", OK: true})
	}
	full, _ := viewData(t, s, "?")
	var stamp string
	if err := json.Unmarshal(full["healthStamp"], &stamp); err != nil {
		t.Fatal(err)
	}
	cursor := string(full["eventsNext"])
	r.report(gateway.Event{Address: "example.org:443", Network: "tcp", Source: "local", OK: true})
	_, regular := viewData(t, s, "?live=1")
	_, nodes := viewData(t, s, "?live=1&scope=groups&delta=1&health="+url.QueryEscape(stamp))
	_, logs := viewData(t, s, "?live=1&scope=trace&delta=1&after="+cursor)
	t.Logf("JSON bytes regular=%d nodes=%d logs=%d", regular, nodes, logs)
	if nodes >= regular/10 || logs >= regular/10 {
		t.Error("unchanged history was retransmitted")
	}
}
