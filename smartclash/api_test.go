package smartclash

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"

	"sync"
	"testing"
	"time"
)

// Only synthetic local subscriptions are staged. These suites never start a
// proxy core, perform live probes, or download a subscription.
const apiFixture = `proxies:
  - {name: '东京 01', type: ss, server: a.private-fixture.invalid, port: 8443, password: only-in-private-config, cipher: aes-256-gcm, udp: true}
  - {name: 'Phoenix 02', type: trojan, server: b.private-fixture.invalid, port: 443, password: only-in-private-config}
  - {name: '香港 03', type: ss, server: c.private-fixture.invalid, port: 8443, password: only-in-private-config, cipher: aes-128-gcm, udp: true}
`

type apiState struct {
	Revision                   string
	Enabled, Running, Rollback bool
	Warning, Pinned            string
	Sources                    []Source
	Groups                     []Group
	Rules                      []Rule
	Members                    map[string][]string
	Preferences                Preferences
}

func apiTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// Windows can keep renamed files delete-pending for a short time. Clean
	// after Service.Close, with bounded retries before testing's final cleanup.
	if goruntime.GOOS == "windows" {
		t.Cleanup(func() {
			for wait := 5 * time.Millisecond; wait <= 160*time.Millisecond; wait *= 2 {
				if os.RemoveAll(dir) == nil {
					return
				}
				time.Sleep(wait)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
	}
	return dir
}
func apiOpen(t *testing.T, dir string) *Service {
	t.Helper()
	// Explicitly isolate from any machine-installed core or real PATH.
	t.Setenv("SMARTCLASH_MIHOMO", filepath.Join(dir, "absent-test-core.exe"))
	s := Open(dir, 17890)
	t.Cleanup(s.Close)
	return s
}
func apiLeaks(b []byte) bool {
	for _, never := range []string{"only-in-private-config", "private-fixture.invalid", "no-browser-token", `"proxy":`, `"password":`, `"server":`, `"url":`} {
		if bytes.Contains(b, []byte(never)) {
			return true
		}
	}
	return false
}
func apiRequest(t *testing.T, s *Service, method, path string, body any, want int, out any) {
	t.Helper()
	var raw []byte
	if text, ok := body.(string); ok {
		raw = []byte(text)
	} else if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/smartclash"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if apiLeaks(w.Body.Bytes()) {
		t.Fatalf("%s leaked a private field", method)
	}
	if w.Code != want {
		t.Fatalf("%s: got status %d, want %d", method, w.Code, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("controller response may be cached")
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}
func apiRead(t *testing.T, s *Service) apiState {
	t.Helper()
	var st apiState
	apiRequest(t, s, http.MethodGet, "", nil, 200, &st)
	if st.Revision == "" {
		t.Fatal("empty revision")
	}
	return st
}
func apiEdit(t *testing.T, s *Service, st apiState, cmd command) apiState {
	t.Helper()
	cmd.Revision = st.Revision
	var next apiState
	apiRequest(t, s, http.MethodPost, "", cmd, 200, &next)
	if next.Revision == "" {
		t.Fatal("empty update snapshot")
	}
	return next
}
func apiStage(t *testing.T, s *Service, st apiState, name string) string {
	t.Helper()
	var p struct {
		Ticket  string
		Sources []struct {
			Name                  string
			Count, Added, Removed int
			Regions               map[string]int
		}
	}
	apiRequest(t, s, "POST", "", command{Op: "preview", Revision: st.Revision, Name: name, Data: apiFixture}, 200, &p)
	if p.Ticket == "" || len(p.Sources) != 1 {
		t.Fatal("missing preview")
	}
	d := p.Sources[0]
	if d.Name != name || d.Count != 3 || d.Added != 3 || d.Removed != 0 || d.Regions["美国"] != 1 || d.Regions["日本"] != 1 {
		t.Fatal("bad preview counts")
	}
	return p.Ticket
}
func apiImport(t *testing.T, s *Service, st apiState, name string) apiState {
	t.Helper()
	ticket := apiStage(t, s, st, name)
	next := apiEdit(t, s, st, command{Op: "apply", Ticket: ticket})
	if next.Revision == st.Revision || len(next.Sources) != len(st.Sources)+1 {
		t.Fatal("subscription not persisted")
	}
	return next
}
func TestSmartAPIPreviewAndRedaction(t *testing.T) {
	dir := apiTempDir(t)
	s := apiOpen(t, dir)
	st := apiRead(t, s)
	if st.Enabled || st.Running || len(st.Sources) != 0 {
		t.Fatal("new instance should be inactive")
	}
	ticket := apiStage(t, s, st, "A")
	if preview := apiRead(t, s); len(preview.Sources) != 0 || preview.Revision != st.Revision {
		t.Fatal("preview mutated live config")
	}
	if _, e := os.Stat(filepath.Join(dir, "smart.json")); !os.IsNotExist(e) {
		t.Fatal("preview wrote credentials")
	}
	apiEdit(t, s, st, command{Op: "cancel", Ticket: ticket})
	apiRequest(t, s, "POST", "", command{Op: "apply", Revision: st.Revision, Ticket: ticket}, 400, nil)
	ticket = apiStage(t, s, st, "A")
	s.pending.until = time.Now().Add(-time.Minute)
	apiRequest(t, s, "POST", "", command{Op: "apply", Revision: st.Revision, Ticket: ticket}, 400, nil)
	st = apiImport(t, s, st, "A")
	if len(st.Groups) != 1 || len(st.Members[st.Groups[0].ID]) != 3 || len(st.Sources[0].Nodes) != 3 {
		t.Fatal("missing default group")
	}
	if st.Sources[0].Nodes[0].Proxy != nil || st.Sources[0].URL != "" {
		t.Fatal("unexpected private fields")
	}
	var light map[string]json.RawMessage
	apiRequest(t, s, "GET", "?live=1", nil, 200, &light)
	if light["sources"] != nil || light["groups"] != nil || light["revision"] == nil {
		t.Fatal("live view should omit static content")
	}

	// Seed a local disk fixture, without making a network request. An existing
	// remote subscription should expose only its origin type, not the URL.
	path := filepath.Join(dir, "smart.json")
	private, err := load(path)
	if err != nil || private.Sources[0].Nodes[0].Proxy["password"] != "only-in-private-config" {
		t.Fatal("disk persistence lost the node definition")
	}
	private.Sources[0].URL = "https://private-fixture.invalid/file?token=no-browser-token"
	if err = persist(path, private); err != nil {
		t.Fatal(err)
	}
	again := apiOpen(t, dir)
	if loaded := apiRead(t, again); len(loaded.Sources) != 1 || loaded.Sources[0].URL != "" {
		t.Fatal("remote subscription was exposed")
	}
}

func TestSmartAPISourceLifecycle(t *testing.T) {
	dir := apiTempDir(t)
	s := apiOpen(t, dir)
	a := apiImport(t, s, apiRead(t, s), "机场 A")
	b := apiImport(t, s, a, "机场 B")
	if len(b.Members[b.Groups[0].ID]) != 6 || b.Sources[0].Nodes[0].ID == b.Sources[1].Nodes[0].ID {
		t.Fatal("sources with duplicate node names must stay distinct")
	}
	id := b.Sources[1].ID
	stale := command{Op: "remove", ID: id, Revision: a.Revision}
	apiRequest(t, s, "POST", "", stale, 409, nil)
	b = apiEdit(t, s, b, command{Op: "rename", ID: id, Name: " 备用线路 "})
	if b.Sources[1].Name != "备用线路" || !b.Rollback {
		t.Fatal("rename/backup failed")
	}
	b = apiEdit(t, s, b, command{Op: "undo"})
	if b.Sources[1].Name != "机场 B" || b.Enabled {
		t.Fatal("restore failed or unexpectedly enabled gateway")
	}
	b = apiEdit(t, s, b, command{Op: "source", ID: id, Enable: false})
	if !b.Sources[1].Disabled || len(b.Members[b.Groups[0].ID]) != 3 {
		t.Fatal("disabled source still eligible")
	}
	b = apiEdit(t, s, b, command{Op: "source", ID: id, Enable: true})
	if b.Sources[1].Disabled || len(b.Members[b.Groups[0].ID]) != 6 {
		t.Fatal("enabled source missing")
	}
	b = apiEdit(t, s, b, command{Op: "remove", ID: id})
	if len(b.Sources) != 1 || b.Rollback || len(b.Members[b.Groups[0].ID]) != 3 {
		t.Fatal("remove retained source or backup")
	}
	apiRequest(t, s, "POST", "", command{Op: "undo", Revision: b.Revision}, 400, nil)
	disk, err := load(filepath.Join(dir, "smart.json"))
	if err != nil || len(disk.Sources) != 1 || disk.Sources[0].ID == id {
		t.Fatal("removed source survived restart")
	}
	if _, err := os.Stat(filepath.Join(dir, "previous.json")); !os.IsNotExist(err) {
		t.Fatal("credentials retained in stale backup")
	}
}

func TestSmartAPIMixedGroupsAndRules(t *testing.T) {
	dir := apiTempDir(t)
	s := apiOpen(t, dir)
	st := apiImport(t, s, apiRead(t, s), "Airport A")
	st = apiImport(t, s, st, "Airport B")
	a, b := st.Sources[0], st.Sources[1]
	jpA, usA, hkA := a.Nodes[0].ID, a.Nodes[1].ID, a.Nodes[2].ID
	jpB, usB := b.Nodes[0].ID, b.Nodes[1].ID
	groups := []Group{
		{Name: "混合", Auto: true, Regions: []string{"日本", "美国"}, Exclude: []string{usB}, Limit: 180, Style: "order"},
		{Name: "指定线路", Include: []string{hkA, jpB}, Limit: 220, Style: "order"},
		{Name: "城市", Auto: true, Sources: []string{b.ID}, Regions: []string{"凤凰城"}, Include: []string{jpA}, Limit: 120, Style: "stable"},
	}
	st = apiEdit(t, s, st, command{Op: "groups", Groups: groups})
	if len(st.Groups) != 3 {
		t.Fatal("missing groups")
	}
	mixed, manual, city := st.Groups[0].ID, st.Groups[1].ID, st.Groups[2].ID
	if !slices.Equal(st.Members[mixed], []string{jpA, usA, jpB}) || !slices.Equal(st.Members[manual], []string{hkA, jpB}) || !slices.Equal(st.Members[city], []string{jpA, usB}) {
		t.Fatal("region, city, source or manual filters diverged")
	}
	st = apiEdit(t, s, st, command{Op: "rules", Rules: []Rule{{Site: "product.example", Groups: []string{manual, mixed}}, {Site: "cdn.product.example", Groups: []string{mixed}}}})
	readOnly := apiOpen(t, dir)
	restored := apiRead(t, readOnly)
	if len(restored.Groups) != 3 || len(restored.Rules) != 2 || restored.Groups[0].ID != mixed || !slices.Equal(restored.Members[city], st.Members[city]) {
		t.Fatal("groups or rules not restored from disk")
	}
	type sim struct {
		Choice         decision
		IDs            []string
		Direct, Cached bool
	}
	lookup := func(path string) sim {
		t.Helper()
		var got sim
		apiRequest(t, readOnly, "GET", "?host="+path, nil, 200, &got)
		return got
	}
	if got := lookup("api.PRODUCT.example"); got.Choice.Group != manual || got.Choice.Node != hkA || got.Choice.Rule != "product.example" || got.Cached || got.Direct {
		t.Fatal("wrong suffix rule")
	}
	if got := lookup("cdn.product.example"); got.Choice.Group != mixed || got.Choice.Rule != "cdn.product.example" {
		t.Fatal("longest matching domain was ignored")
	}
	if got := lookup("notproduct.example"); got.Choice.Rule != "" || got.Choice.Group != mixed {
		t.Fatal("partial domain match")
	}
	if got := lookup("cdn.product.example&udp=1"); slices.Contains(got.IDs, usA) || !slices.Contains(got.IDs, jpA) {
		t.Fatal("non-UDP members in UDP candidates")
	}
	for _, q := range []string{"100.80.1.1", "device.example.ts.net", "public.example&port=22", "127.0.0.1"} {
		if got := lookup(q); !got.Direct || len(got.IDs) != 0 || got.Choice.Node != "" {
			t.Error("management route not protected")
		}
	}
	apiRequest(t, readOnly, "GET", "?host=https://invalid", nil, 400, nil)
	restored = apiEdit(t, readOnly, restored, command{Op: "pin", ID: usA, Minutes: 5})
	if restored.Pinned != usA || lookup("notproduct.example").Choice.Node != usA {
		t.Fatal("pin was ignored")
	}
	restored = apiEdit(t, readOnly, restored, command{Op: "avoid", ID: usA, Minutes: 5})
	if slices.Contains(lookup("notproduct.example").IDs, usA) {
		t.Fatal("avoided node still selectable")
	}
	apiRequest(t, readOnly, "POST", "", command{Op: "groups", Groups: restored.Groups[1:], Revision: restored.Revision}, 400, nil)
	if got := apiRead(t, readOnly); got.Revision != restored.Revision {
		t.Fatal("referenced group removal changed live settings")
	}
}

func TestSmartAPIRejectsInvalidChanges(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	apiRequest(t, s, "PATCH", "", nil, 405, nil)
	for _, msg := range []string{`{} {}`, `{"op":"settings","surprise":true}`, `{`} {
		apiRequest(t, s, "POST", "", msg, 400, nil)
	}
	invalid := st.Preferences
	invalid.Port = 65536
	for _, cmd := range []command{
		{Op: "preview", Data: "proxies: []"},
		{Op: "preview", Data: "not-a-subscription-containing-only-in-private-config"},
		{Op: "preview", Data: "https://127.0.0.1:9090/secret?token=no-browser-token"},
		{Op: "apply", Ticket: "wrong"},
		{Op: "settings", Preferences: invalid},
		{Op: "groups", Groups: []Group{{Name: "bad", Limit: -1, Style: "speed"}}},
		{Op: "rules", Rules: []Rule{{Site: "site.invalid", Groups: []string{"missing"}}}},
		{Op: "switch", Enable: true},
		{Op: "pin", ID: "unknown", Minutes: 10},
		{Op: "unrecognized"},
	} {
		cmd.Revision = st.Revision
		apiRequest(t, s, "POST", "", cmd, 400, nil)
	}
	if got := apiRead(t, s); got.Revision != st.Revision || got.Enabled || len(got.Sources) != 0 {
		t.Fatal("invalid changes mutated live state")
	}
}

// The reserved listener makes the bind failure deterministic. Once
// released, only a direct-only loopback gateway is ever started.
func TestSmartAPIDirectLifecycle(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	st := apiRead(t, s)
	p := st.Preferences
	p.Mode = "direct"
	p.Port = ln.Addr().(*net.TCPAddr).Port
	st = apiEdit(t, s, st, command{Op: "settings", Preferences: p})
	apiRequest(t, s, "POST", "", command{Op: "switch", Enable: true, Revision: st.Revision}, 400, nil)
	if after := apiRead(t, s); after.Revision != st.Revision || after.Enabled || after.Running {
		t.Fatal("failed startup persisted as running")
	}
	if err = ln.Close(); err != nil {
		t.Fatal(err)
	}
	st = apiEdit(t, s, st, command{Op: "switch", Enable: true})
	if on, port := s.Status(); !st.Running || !st.Enabled || !on || port != p.Port {
		t.Fatal("did not bind chosen port")
	}
	var result struct{ Direct bool }
	apiRequest(t, s, "GET", "?host=external.example", nil, 200, &result)
	if !result.Direct {
		t.Fatal("preview ignored direct mode")
	}
	st = apiEdit(t, s, st, command{Op: "switch", Enable: false})
	if st.Running || st.Enabled {
		t.Fatal("gateway still enabled")
	}
}

func TestSmartAPIConcurrentViews(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "Concurrent test")
	web := httptest.NewServer(s)
	defer web.Close()
	client := web.Client()
	client.Timeout = 5 * time.Second
	g := st.Groups[0]
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 6 {
		wg.Go(func() {
			<-start
			for round := range 24 {
				path := []string{"", "?host=login.example", "?live=1"}[(round+i)%3]
				resp, err := client.Get(web.URL + "/api/smartclash" + path)
				if err != nil {
					t.Error(err)
					return
				}
				b, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 200 || !json.Valid(b) || apiLeaks(b) {
					t.Error("invalid concurrent view")
					return
				}
				if path == "" {
					var doc apiState
					if json.Unmarshal(b, &doc) != nil || len(doc.Groups) != 1 || doc.Revision == "" {
						t.Error("missing snapshot metadata")
						return
					}
					expected := 3
					if len(doc.Groups[0].Regions) > 0 {
						expected = 1
					}
					if got := len(doc.Members[doc.Groups[0].ID]); got != expected {
						t.Errorf("mixed snapshots: got %d members, expected %d", got, expected)
						return
					}
				}
			}
		})
	}
	close(start)
	for i := range 12 {
		g.Limit = 100 + i
		g.Regions = nil
		if i%2 == 0 {
			g.Regions = []string{"日本"}
		}
		st = apiEdit(t, s, st, command{Op: "groups", Groups: []Group{g}})
	}
	wg.Wait()
}

func TestSmartAPIBrokenStore(t *testing.T) {
	dir := apiTempDir(t)
	path := filepath.Join(dir, "smart.json")
	bad := []byte("not-valid-json/no-browser-token")
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	s := apiOpen(t, dir)
	st := apiRead(t, s)
	if st.Warning == "" || st.Enabled || st.Running {
		t.Fatal("malformed store must be read-only")
	}
	apiRequest(t, s, "POST", "", command{Op: "settings", Revision: st.Revision, Preferences: st.Preferences}, 409, nil)
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, bad) {
		t.Fatal("damaged store overwritten")
	}
}

func TestSmartAPIProbeLabels(t *testing.T) {
	for code, want := range map[string]string{
		"timeout": "请求超时", "connect": "连接失败", "tls": "TLS 失败", "dns": "DNS 失败",
		"core": "内核异常", "http_403": "HTTP 403", "http_503": "HTTP 503",
		"http_200": "HTTP 200", "http_invalid": "测速失败", "unknown": "测速失败",
	} {
		if got := failureLabel(code); got != want {
			t.Errorf("failureLabel(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestSmartAPIProbeTargetChange(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "test")
	id := st.Sources[0].Nodes[0].ID
	old, gen := s.live.Load(), s.generation.Load()
	s.recordProbe(old, gen, id, 81*time.Millisecond, nil)
	s.recordProbe(old, gen, id, 0, context.DeadlineExceeded)
	sample := func(query string) sampleView {
		t.Helper()
		var v struct{ Samples map[string]sampleView }
		apiRequest(t, s, "GET", query, nil, 200, &v)
		return v.Samples[id]
	}
	if h := sample("?live=1"); h.Failure != "请求超时" || h.Reason != "timeout" || h.Median != 81 {
		t.Fatalf("missing failed probe details: %+v", h)
	}
	p := st.Preferences
	p.Target = "github"
	next := apiEdit(t, s, st, command{Op: "settings", Preferences: p})
	s.recordProbe(old, gen, id, 211*time.Millisecond, nil)
	if h := sample(""); h.Samples != 0 {
		t.Fatal("late sample contaminated a different target")
	}
	s.recordProbe(s.live.Load(), s.generation.Load(), id, 43*time.Millisecond, nil)
	if h := sample("?live=1"); h.Median != 43 || h.Samples != 1 || h.Failure != "" {
		t.Fatalf("wrong second target samples: %+v", h)
	}
	apiEdit(t, s, next, command{Op: "settings", Preferences: st.Preferences})
	if h := sample(""); h.Median != 81 || h.Samples != 2 || h.Reason != "timeout" {
		t.Fatalf("first target history lost: %+v", h)
	}
	s.recordProbe(s.live.Load(), s.generation.Load(), id, 80*time.Millisecond, nil)
	if h := sample("?live=1"); h.Failure != "" || h.Reason != "" || h.Fails != 0 {
		t.Fatal("success did not clear previous failure")
	}
}
