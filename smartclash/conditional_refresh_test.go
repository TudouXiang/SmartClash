package smartclash

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartclash.app/smartclash/feed"
)

// All tests in this file use synthetic local fixtures and injected fetches.
// They never resolve a subscription hostname or start a proxy core.

func refreshFixture(t *testing.T) (*Service, *runtime, apiState, string) {
	t.Helper()
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "订阅")
	v := s.live.Load()
	f := &v.c.Sources[0]
	f.URL = "https://feed.example.org/sub?token=no-browser-token"
	f.URLHash = feed.URLKey(f.URL)
	f.ETag = `"v1"`
	f.Modified = "Mon, 28 Dec 2026 01:00:00 GMT"
	f.Updated -= 21600
	f.NextCheck = time.Now().Unix() + 21600
	return s, v, st, f.ID
}

func TestConditionalManual304KeepsRuntimeAndMetadata(t *testing.T) {
	s, v, st, id := refreshFixture(t)
	f := &v.c.Sources[0]
	gen := s.generation.Load()
	updated := f.Updated
	quota := f.Quota
	var gotPrior feed.Conditional
	result, err := s.stageWithResults(t.Context(), v, command{ID: id}, func(_ context.Context, raw, source string, prior feed.Conditional) (feed.Result, error) {
		gotPrior = prior
		return feed.Result{NotModified: true, ETag: `"v2"`, Modified: "Tue, 29 Dec 2026 01:00:00 GMT", NextCheck: 21600}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPrior.ETag != `"v1"` || gotPrior.Modified == "" || gotPrior.URLHash != feed.URLKey(f.URL) {
		t.Fatalf("missing prior validators: %+v", gotPrior)
	}
	pending := s.pending
	if pending == nil || !pending.metadataOnly {
		t.Fatal("304 should use the metadata-only apply path")
	}
	_ = result
	if err := s.edit(v, command{Op: "apply", Ticket: pending.key}); err != nil {
		t.Fatal(err)
	}
	next := s.live.Load()
	src := next.c.Sources[0]
	if next.rt != v.rt || s.generation.Load() != gen || src.Updated == updated || src.Quota != quota || src.ETag != `"v2"` || src.Modified != "Tue, 29 Dec 2026 01:00:00 GMT" {
		t.Fatalf("304 changed runtime or lost metadata: %+v", src)
	}
	if len(src.Nodes) != 3 {
		t.Fatal("304 lost nodes")
	}
	if got := apiRead(t, s); got.Revision == st.Revision || len(got.Sources) != 1 || len(got.Sources[0].Nodes) != 3 {
		t.Fatal("browser snapshot did not retain source")
	}
}

func TestManual304DoesNotClearQuota(t *testing.T) {
	s, v, _, id := refreshFixture(t)
	f := &v.c.Sources[0]
	f.Quota = feed.Quota{Used: 12, Total: 100, Expire: 123456}
	_, err := s.stageWithResults(t.Context(), v, command{ID: id}, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{NotModified: true, ETag: `"v2"`, NextCheck: 21600}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.edit(v, command{Op: "apply", Ticket: s.pending.key}); err != nil {
		t.Fatal(err)
	}
	if got := s.live.Load().c.Sources[0].Quota; got != (feed.Quota{Used: 12, Total: 100, Expire: 123456}) {
		t.Fatalf("304 cleared quota: %+v", got)
	}
}

func TestAuto304KeepsNodesHealthAndGeneration(t *testing.T) {
	s, v, _, id := refreshFixture(t)
	gen := s.generation.Load()
	oldUpdated := v.c.Sources[0].Updated
	oldQuota := v.c.Sources[0].Quota
	s.recordProbe(v, gen, v.c.Sources[0].Nodes[0].ID, 42*time.Millisecond, nil)
	now := time.Now().Unix()
	s.autoRefreshWith(v, id, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{NotModified: true, ETag: `"v2"`, Modified: "Tue, 29 Dec 2026 01:00:00 GMT", NextCheck: 21600}, nil
	})
	next := s.live.Load()
	f := next.c.Sources[0]
	if next.rt != v.rt || s.generation.Load() != gen || f.Updated == oldUpdated || f.Quota != oldQuota || f.ETag != `"v2"` {
		t.Fatalf("304 changed runtime or metadata: %+v", f)
	}
	if len(f.Nodes) != 3 || len(next.rt.samples) == 0 || next.rt.samples[f.Nodes[0].ID].Samples == 0 {
		t.Fatal("304 lost nodes or health")
	}
	if f.NextCheck < now+21600 {
		t.Fatalf("304 shortened refresh cadence: %d", f.NextCheck)
	}
}

func TestAuto200NodeChangePreservesHealthAndPrunesRemoved(t *testing.T) {
	s, v, _, id := refreshFixture(t)
	oldGen := s.generation.Load()
	oldNodes := append([]feed.Node(nil), v.c.Sources[0].Nodes...)
	s.recordProbe(v, oldGen, oldNodes[0].ID, 51*time.Millisecond, nil)
	s.recordProbe(v, oldGen, oldNodes[1].ID, 61*time.Millisecond, nil)
	// Replace the third node with a different endpoint. Dropping one out
	// of three without replacement would trip the >25% shrink guard.
	s.recordProbe(v, oldGen, oldNodes[2].ID, 75*time.Millisecond, nil)
	changed, err := feed.Parse([]byte(strings.Replace(apiFixture, "c.private-fixture", "other.private-fixture", 1)), id)
	if err != nil || len(changed) != 3 || changed[2].ID == oldNodes[2].ID {
		t.Fatal("fixture did not replace exactly one endpoint", err)
	}
	s.autoRefreshWith(v, id, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{Nodes: changed, Quota: feed.Quota{Total: 200}, ETag: `"v2"`, NextCheck: 21600}, nil
	})
	next := s.live.Load()
	if next == v || s.generation.Load() == oldGen {
		t.Fatal("node change did not install a new runtime")
	}
	if len(next.c.Sources[0].Nodes) != 3 || next.c.Sources[0].Quota.Total != 200 {
		t.Fatalf("new nodes not installed: %+v", next.c.Sources[0])
	}
	if next.rt.samples[oldNodes[0].ID].Samples == 0 || next.rt.samples[oldNodes[1].ID].Samples == 0 {
		t.Fatal("health for retained nodes was lost")
	}
	if _, ok := next.rt.samples[oldNodes[2].ID]; ok {
		t.Fatal("removed node health was retained")
	}
}

func TestAutoFailureAndSharpDropPreserveConfigAndBackoff(t *testing.T) {
	s, v, _, id := refreshFixture(t)
	oldNodes := append([]feed.Node(nil), v.c.Sources[0].Nodes...)
	oldGen := s.generation.Load()
	now := time.Now().Unix()
	s.autoRefreshWith(v, id, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{}, errors.New("synthetic failure")
	})
	next := s.live.Load()
	if next.rt != v.rt || s.generation.Load() != oldGen || len(next.c.Sources[0].Nodes) != len(oldNodes) {
		t.Fatal("download failure altered live config")
	}
	if next.c.Sources[0].RetryAfter < now+21600 {
		t.Fatalf("failure created a tight retry loop: %d", next.c.Sources[0].RetryAfter)
	}
	// A response that removes more than 25% of nodes must be rejected too.
	v = next
	s.autoRefreshWith(v, id, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{Nodes: oldNodes[:1], ETag: `"v2"`, NextCheck: 21600}, nil
	})
	next = s.live.Load()
	if next.rt != v.rt || len(next.c.Sources[0].Nodes) != len(oldNodes) {
		t.Fatal("sharp node drop replaced live config")
	}
	if next.c.Sources[0].RetryAfter < now+21600 {
		t.Fatalf("sharp drop created a tight retry loop: %d", next.c.Sources[0].RetryAfter)
	}
}

func TestLocalPasteApplyInstallsRuntime(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	old := s.live.Load()
	oldGen := s.generation.Load()
	var p struct {
		Ticket  string
		Sources []struct{ Count int }
	}
	apiRequest(t, s, http.MethodPost, "", command{Op: "preview", Revision: st.Revision, Name: "本地", Data: apiFixture}, 200, &p)
	if p.Ticket == "" || len(p.Sources) != 1 || p.Sources[0].Count != 3 {
		t.Fatalf("local preview failed: %+v", p)
	}
	if s.pending == nil || s.pending.metadataOnly {
		t.Fatal("local paste was marked metadata-only")
	}
	next := apiEdit(t, s, st, command{Op: "apply", Ticket: p.Ticket})
	if s.live.Load() == old || s.generation.Load() == oldGen {
		t.Fatal("local paste did not rebuild runtime")
	}
	if len(next.Sources) != 1 || len(next.Sources[0].Nodes) != 3 || len(next.Members[next.Groups[0].ID]) != 3 {
		t.Fatal("local paste nodes missing from shared snapshot")
	}
}

func TestConditionalMetadataPersistsAndBrowserDoesNotExposeIt(t *testing.T) {
	dir := apiTempDir(t)
	s := apiOpen(t, dir)
	st := apiImport(t, s, apiRead(t, s), "订阅")
	f := &s.live.Load().c.Sources[0]
	f.URL = "https://feed.example.org/sub?token=no-browser-token"
	f.URLHash = feed.URLKey(f.URL)
	f.ETag = `"secret-etag-value"`
	f.Modified = "Mon, 28 Dec 2026 01:00:00 GMT"
	f.NextCheck = 123456789
	f.RetryAfter = 123456790
	if err := persist(filepath.Join(dir, "smart.json"), s.live.Load().c); err != nil {
		t.Fatal(err)
	}
	loaded, err := load(filepath.Join(dir, "smart.json"))
	if err != nil || loaded.Sources[0].ETag != f.ETag || loaded.Sources[0].Modified != f.Modified || loaded.Sources[0].URLHash != f.URLHash || loaded.Sources[0].NextCheck != f.NextCheck || loaded.Sources[0].RetryAfter != f.RetryAfter {
		t.Fatalf("validators did not persist: %+v, %v", loaded.Sources, err)
	}
	if err := persist(filepath.Join(dir, "smart.json"), loaded); err != nil {
		t.Fatal(err)
	}
	reopened := apiOpen(t, dir)
	var raw map[string]json.RawMessage
	apiRequest(t, reopened, http.MethodGet, "?scope=sources", nil, 200, &raw)
	for _, key := range []string{"etag", "modified", "urlHash", "nextCheck", "retryAfter"} {
		if strings.Contains(string(raw["sources"]), `"`+key+`"`) {
			t.Fatalf("browser snapshot exposed %s", key)
		}
	}
	if strings.Contains(string(raw["sources"]), f.ETag) || strings.Contains(string(raw["sources"]), f.Modified) {
		t.Fatal("browser snapshot exposed validator value")
	}
	if got := apiRead(t, reopened); got.Revision != st.Revision || len(got.Sources) != 1 {
		t.Fatal("reopened service lost source")
	}
}

func TestDueSourceHonorsNextCheckAndBackoff(t *testing.T) {
	s := &Service{}
	now := int64(1_000_000)
	sources := []Source{
		{ID: "ready", URL: "https://a.example.org/sub", Updated: now - 10, NextCheck: now - 1},
		{ID: "backoff", URL: "https://b.example.org/sub", Updated: now - 10, NextCheck: now - 1, RetryAfter: now + 100},
		{ID: "legacy", URL: "https://c.example.org/sub", Updated: now - 21600},
	}
	if got := s.dueSource(sources, now); got != "ready" {
		t.Fatalf("expected ready source, got %q", got)
	}
	s.refreshCursor = 0
	sources = sources[1:]
	if got := s.dueSource(sources, now); got != "legacy" {
		t.Fatalf("backoff source should be skipped, got %q", got)
	}
	if got := s.dueSource(sources[:1], now); got != "" {
		t.Fatalf("backoff source returned early: %q", got)
	}
}

func TestStageWithLegacyFetcherStillWorks(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	var calls int
	p := testImportPreview(t, s, "https://feed.example.org/sub", func(_ context.Context, raw, id string) ([]feed.Node, feed.Quota, error) {
		calls++
		nodes, err := feed.Parse([]byte(apiFixture), id)
		return nodes, feed.Quota{Total: 50}, err
	})
	if calls != 1 || p.Ticket == "" || len(p.Sources) != 1 {
		t.Fatal("legacy fetcher compatibility broke")
	}
	if saved := apiEdit(t, s, st, command{Op: "apply", Ticket: p.Ticket}); len(saved.Sources) != 1 || saved.Sources[0].Quota.Total != 50 {
		t.Fatal("legacy fetcher result not applied")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "smart.json")); err != nil {
		t.Fatal(err)
	}
}

func TestManualIdentical200PreservesGateway(t *testing.T) {
	s, v, _, id := refreshFixture(t)
	f := v.c.Sources[0]
	gen := s.generation.Load()
	_, err := s.stageWithResults(t.Context(), v, command{ID: id}, func(context.Context, string, string, feed.Conditional) (feed.Result, error) {
		return feed.Result{Nodes: f.Nodes, Quota: feed.Quota{Total: 400}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.edit(v, command{Op: "apply", Ticket: s.pending.key}); err != nil {
		t.Fatal(err)
	}
	if s.generation.Load() != gen || s.live.Load().c.Sources[0].Quota.Total != 400 {
		t.Fatal("unchanged 200 reset the runtime or lost updated quota")
	}
}
