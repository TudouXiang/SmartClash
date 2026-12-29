package smartclash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"
)

const (
	exitCheckTimeout = 2 * time.Second
	exitCheckGood    = 15 * time.Second
	exitCheckRetry   = 30 * time.Second
	exitOutputLimit  = 1 << 20
)

type exitRouteStatus struct {
	Enabled bool   `json:"enabled"`
	Active  bool   `json:"active"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
}

type exitWatcher struct {
	mu         sync.Mutex
	enabled    bool
	proxyOn    bool
	state      string
	reason     string
	version    uint64
	nextCheck  time.Time
	inFlight   bool
	closed     bool
	generation uint64
	cancel     context.CancelFunc
	run        func(context.Context) (bool, error)
	wg         sync.WaitGroup
	onChange   func()
}

func (w *exitWatcher) configure(enabled, proxyOn bool) {
	w.mu.Lock()
	first := w.state == ""
	if first {
		w.state, w.reason = "off", "未启用出口协同"
	}
	if !first && w.enabled == enabled && w.proxyOn == proxyOn {
		w.mu.Unlock()
		return
	}
	w.enabled, w.proxyOn = enabled, proxyOn
	w.generation++
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
	w.inFlight = false
	w.nextCheck = time.Time{}
	var activeChanged bool
	switch {
	case !enabled:
		activeChanged = w.setStateLocked("off", "未启用出口协同")
	case !proxyOn:
		activeChanged = w.setStateLocked("inactive", "仅在本机代理直连优先时检测出口")
	default:
		activeChanged = w.setStateLocked("checking", "正在确认 Tailscale 出口")
	}
	w.mu.Unlock()
	if activeChanged && w.onChange != nil {
		w.onChange()
	}
}

func (w *exitWatcher) setStateLocked(state, reason string) bool {
	oldActive := w.state == "active"
	changed := w.state != state || w.reason != reason
	w.state, w.reason = state, reason
	if changed {
		w.version++
	}
	return oldActive != (state == "active")
}

func (w *exitWatcher) statusAndVersion() (exitRouteStatus, uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, reason := w.state, w.reason
	if state == "" {
		state, reason = "off", "未启用出口协同"
	}
	return exitRouteStatus{Enabled: w.enabled, Active: state == "active", State: state, Reason: reason}, w.version
}

func (w *exitWatcher) status() exitRouteStatus {
	st, _ := w.statusAndVersion()
	return st
}

func (w *exitWatcher) active() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enabled && w.proxyOn && w.state == "active"
}

// tick is cheap and non-blocking. It launches at most one bounded probe, and
// requests only read the cached state. A stale active result remains usable
// until the refresh finishes, avoiding a routing flap during the probe.
func (w *exitWatcher) tick(now time.Time) {
	w.mu.Lock()
	if w.closed || !w.enabled || !w.proxyOn || w.inFlight || now.Before(w.nextCheck) {
		w.mu.Unlock()
		return
	}
	w.inFlight = true
	gen := w.generation
	ctx, cancel := context.WithTimeout(context.Background(), exitCheckTimeout)
	w.cancel = cancel
	run := w.run
	w.wg.Add(1)
	w.mu.Unlock()

	go func() {
		defer w.wg.Done()
		defer cancel()
		if run == nil {
			run = detectTailscaleExit
		}
		active, err := run(ctx)
		w.mu.Lock()
		if gen != w.generation || w.closed || !w.enabled || !w.proxyOn {
			w.mu.Unlock()
			return
		}
		w.inFlight = false
		w.cancel = nil
		now := time.Now()
		var activeChanged bool
		if err != nil {
			w.nextCheck = now.Add(exitCheckRetry)
			activeChanged = w.setStateLocked("unknown", "暂时无法确认 Tailscale 出口，沿用原有分流")
		} else if active {
			w.nextCheck = now.Add(exitCheckGood)
			activeChanged = w.setStateLocked("active", "本机公网请求交给 Tailscale 出口")
		} else {
			w.nextCheck = now.Add(exitCheckRetry)
			activeChanged = w.setStateLocked("inactive", "未检测到已连接的 Tailscale 出口")
		}
		w.mu.Unlock()
		if activeChanged && w.onChange != nil {
			w.onChange()
		}
	}()
}

func (w *exitWatcher) close() {
	w.mu.Lock()
	w.closed = true
	w.generation++
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
	w.mu.Unlock()
	w.wg.Wait()
}

type boundedOutput struct {
	buf bytes.Buffer
	max int
	bad bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.bad || b.buf.Len()+len(p) > b.max {
		b.bad = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func tailscaleBinary() string {
	if custom := strings.TrimSpace(os.Getenv("SMARTCLASH_TAILSCALE")); custom != "" {
		if filepath.IsAbs(custom) {
			if info, err := os.Stat(custom); err == nil && !info.IsDir() {
				return custom
			}
		} else if file, err := exec.LookPath(custom); err == nil && filepath.IsAbs(file) {
			return file
		}
		return ""
	}
	if file, err := exec.LookPath("tailscale"); err == nil && filepath.IsAbs(file) {
		return file
	}
	var paths []string
	if goruntime.GOOS == "windows" {
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if root != "" {
				paths = append(paths, filepath.Join(root, "Tailscale", "tailscale.exe"))
			}
		}
	} else {
		paths = append(paths, "/usr/bin/tailscale", "/usr/local/bin/tailscale", "/opt/homebrew/bin/tailscale")
	}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

type tailscaleExitState struct {
	BackendState   string `json:"BackendState"`
	ExitNodeStatus *struct {
		ID           string   `json:"ID"`
		Online       *bool    `json:"Online"`
		TailscaleIPs []string `json:"TailscaleIPs"`
	} `json:"ExitNodeStatus"`
}

func parseTailscaleExit(data []byte) (bool, error) {
	var state tailscaleExitState
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&state); err != nil {
		return false, errors.New("Tailscale 状态无法解析")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return false, errors.New("Tailscale 状态包含多余内容")
	}
	if state.BackendState != "Running" || state.ExitNodeStatus == nil {
		return false, nil
	}
	n := state.ExitNodeStatus
	if n.Online != nil && !*n.Online {
		return false, nil
	}
	if strings.TrimSpace(n.ID) != "" {
		return true, nil
	}
	for _, raw := range n.TailscaleIPs {
		if ip, err := netip.ParseAddr(strings.TrimSuffix(raw, "/32")); err == nil && !ip.IsUnspecified() {
			return true, nil
		}
		if prefix, err := netip.ParsePrefix(raw); err == nil && !prefix.Addr().IsUnspecified() {
			return true, nil
		}
	}
	return false, nil
}

func detectTailscaleExit(ctx context.Context) (bool, error) {
	bin := tailscaleBinary()
	if bin == "" {
		return false, errors.New("未找到 Tailscale")
	}
	cmd := exec.CommandContext(ctx, bin, "status", "--peers=false", "--json")
	cmd.WaitDelay = 500 * time.Millisecond
	hideChildWindow(cmd)
	out := &boundedOutput{max: exitOutputLimit}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil {
		return false, errors.New("Tailscale 状态查询失败")
	}
	if out.bad {
		return false, errors.New("Tailscale 状态输出过大")
	}
	return parseTailscaleExit(out.buf.Bytes())
}
