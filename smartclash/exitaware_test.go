package smartclash

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTailscaleExitParsing(t *testing.T) {
	for _, tc := range []struct {
		name string
		json string
		want bool
		bad  bool
	}{
		{"running-id", `{"BackendState":"Running","ExitNodeStatus":{"ID":"node-key"}}`, true, false},
		{"real-shape", `{"Version":"1.88","BackendState":"Running","Self":{"ID":"self","TailscaleIPs":["100.64.0.1"]},"User":{"ID":1},"Peer":{},"ExitNodeStatus":{"ID":"node-key","Online":true,"TailscaleIPs":["100.64.0.2/32"]}}`, true, false},
		{"running-ip", `{"BackendState":"Running","ExitNodeStatus":{"TailscaleIPs":["100.64.1.2/32"]}}`, true, false},
		{"offline", `{"BackendState":"Running","ExitNodeStatus":{"ID":"node-key","Online":false}}`, false, false},
		{"empty", `{"BackendState":"Running","ExitNodeStatus":{}}`, false, false},
		{"stopped", `{"BackendState":"Stopped","ExitNodeStatus":{"ID":"node-key"}}`, false, false},
		{"no-exit", `{"BackendState":"Running","ExitNodeStatus":null}`, false, false},
		{"invalid", `{"BackendState":"Running"`, false, true},
		{"extra", `{"BackendState":"Running"} {}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTailscaleExit([]byte(tc.json))
			if (err != nil) != tc.bad || got != tc.want {
				t.Fatalf("got %v %v", got, err)
			}
		})
	}
}

func TestExitWatcherLifecycle(t *testing.T) {
	w := &exitWatcher{}
	if st := w.status(); st.State != "off" || st.Enabled || st.Active {
		t.Fatalf("zero state: %+v", st)
	}
	var calls atomic.Int32
	release := make(chan struct{})
	w.run = func(ctx context.Context) (bool, error) {
		calls.Add(1)
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	w.configure(true, true)
	if st := w.status(); st.State != "checking" || st.Active {
		t.Fatalf("enabled state: %+v", st)
	}
	w.tick(time.Now())
	w.tick(time.Now())
	for calls.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	w.tick(time.Now())
	if calls.Load() != 1 {
		t.Fatalf("not single-flight: %d", calls.Load())
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for w.status().State != "active" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := w.status(); !st.Active || st.State != "active" {
		t.Fatalf("active state: %+v", st)
	}
	w.configure(false, true)
	if st := w.status(); st.State != "off" || st.Active {
		t.Fatalf("disabled state: %+v", st)
	}
	w.close()
}

func TestExitWatcherErrorAndClose(t *testing.T) {
	w := &exitWatcher{run: func(context.Context) (bool, error) { return false, errors.New("private detail") }}
	w.configure(true, true)
	w.tick(time.Now())
	deadline := time.Now().Add(time.Second)
	for w.status().State != "unknown" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	st := w.status()
	if st.State != "unknown" || st.Active || strings.Contains(st.Reason, "private") {
		t.Fatalf("error state leaked or wrong: %+v", st)
	}
	w.close()
}

func TestExitWatcherCacheAndActiveCallback(t *testing.T) {
	w := &exitWatcher{}
	var calls, clears atomic.Int32
	w.onChange = func() { clears.Add(1) }
	w.run = func(context.Context) (bool, error) { calls.Add(1); return true, nil }
	w.configure(true, true)
	if clears.Load() != 0 {
		t.Fatal("checking state cleared routes")
	}
	w.tick(time.Now())
	deadline := time.Now().Add(time.Second)
	for w.status().State != "active" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if clears.Load() != 1 || !w.active() {
		t.Fatalf("activation callback=%d active=%v", clears.Load(), w.active())
	}
	w.tick(time.Now())
	if calls.Load() != 1 {
		t.Fatalf("active cache expired early: %d", calls.Load())
	}
	w.configure(false, true)
	if clears.Load() != 2 || w.active() {
		t.Fatalf("deactivation callback=%d active=%v", clears.Load(), w.active())
	}
	w.close()
}

func TestExitRouteSettingsAndSnapshot(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	if st.Preferences.FollowExit {
		t.Fatal("followExit must default off")
	}
	p := st.Preferences
	p.FollowExit = true
	next := apiEdit(t, s, st, command{Op: "settings", Preferences: p})
	if next.Preferences.FollowExit != true {
		t.Fatal("followExit not persisted")
	}
	if !next.Preferences.FollowExit {
		t.Fatal("followExit not persisted")
	}
	raw := s.view(false).(map[string]any)
	exit, ok := raw["exitRoute"].(exitRouteStatus)
	if !ok || !exit.Enabled || exit.State != "inactive" {
		t.Fatalf("unexpected exit route %+v", raw["exitRoute"])
	}
	var stamp string
	if err := json.Unmarshal(mustView(t, s, "?live=1&scope=settings&delta=1")["stamp"], &stamp); err != nil || stamp == "" {
		t.Fatalf("missing stamp %v", err)
	}
	unchanged, _ := viewData(t, s, "?live=1&scope=settings&delta=1&since="+url.QueryEscape(stamp))
	if unchanged["unchanged"] == nil {
		t.Fatalf("unchanged exit state was not compact: sent=%q stamp=%s", stamp, unchanged["stamp"])
	}
	s.exit.mu.Lock()
	s.exit.version++
	s.exit.mu.Unlock()
	changed, _ := viewData(t, s, "?live=1&scope=settings&delta=1&since="+url.QueryEscape(stamp))
	if changed["unchanged"] != nil || changed["exitRoute"] == nil {
		t.Fatal("exit state change was suppressed")
	}
}

func TestExitRoutePreviewAndCacheClear(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	p := st.Preferences
	p.FollowExit = true
	next := apiEdit(t, s, st, command{Op: "settings", Preferences: p})
	// Proxy is disabled in this isolated fixture, so detection must stay idle.
	preview := mustView(t, s, "?host=example.com&port=443&udp=0")
	var got struct {
		Exit bool     `json:"exit"`
		IDs  []string `json:"ids"`
	}
	if err := json.Unmarshal(mustRaw(t, preview), &got); err != nil || got.Exit {
		t.Fatalf("inactive preview: %+v %v", got, err)
	}
	s.exit.configure(true, true)
	s.exit.mu.Lock()
	s.exit.setStateLocked("active", "已选出口")
	s.exit.mu.Unlock()
	for _, q := range []string{"?host=example.com&port=443&udp=1", "?host=example.com&port=443"} {
		if err := json.Unmarshal(mustRaw(t, mustView(t, s, q)), &got); err != nil || !got.Exit || len(got.IDs) != 0 {
			t.Fatal("active exit preview still selected a local node")
		}
	}
	if err := json.Unmarshal(mustRaw(t, mustView(t, s, "?host=example.com&port=22")), &got); err != nil || got.Exit {
		t.Fatal("exit preview shadowed SSH")
	}
	next.Preferences.Mode = "direct"
	apiEdit(t, s, next, command{Op: "settings", Preferences: next.Preferences})
	if st := s.exit.status(); st.State != "inactive" {
		t.Fatalf("direct mode started exit detection: %+v", st)
	}
}

func mustRaw(t *testing.T, m map[string]json.RawMessage) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustView(t *testing.T, s *Service, query string) map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/"+query, nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTailscaleBinaryOverrideRejectsBadPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SMARTCLASH_TAILSCALE", filepath.Join(dir, "missing"))
	if got := tailscaleBinary(); got != "" {
		t.Fatalf("accepted missing binary %q", got)
	}
	t.Setenv("SMARTCLASH_TAILSCALE", dir)
	if got := tailscaleBinary(); got != "" {
		t.Fatalf("accepted directory %q", got)
	}
	file := filepath.Join(dir, "tailscale")
	if err := os.WriteFile(file, []byte("test"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMARTCLASH_TAILSCALE", file)
	if got := tailscaleBinary(); got != file {
		t.Fatalf("custom binary not honored: %q", got)
	}
}
