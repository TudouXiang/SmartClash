package smartclash

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Shared runs one proxy per profile, regardless of which user interface starts
// first. A process lock (not a PID or the presence of a file) owns the profile.
// Other front ends forward the narrowly scoped SmartClash API over loopback.
// Orbit operator keys and browser headers never cross this private connection.
type Shared struct {
	dir     string
	port    int
	mu      sync.RWMutex
	owner   *Service
	closed  bool
	release func()
	server  *http.Server
	client  *http.Client
	cancel  context.CancelFunc
	done    chan struct{}
}
type peer struct {
	Port int
	Key  string
}

func DefaultDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(base, "SmartClash")
	legacy := filepath.Join(base, "Orbit", "services.json.smartclash")
	if _, e := os.Stat(filepath.Join(dir, "smart.json")); os.IsNotExist(e) {
		if _, e = os.Stat(filepath.Join(legacy, "smart.json")); e == nil {
			return legacy
		}
	}
	return dir
}

func Join(dir string, port int) *Shared {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Shared{dir: dir, port: port, done: make(chan struct{}), cancel: cancel, client: &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: time.Second}).DialContext, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}, Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	s.acquire()
	go func() {
		defer close(s.done)
		t := time.NewTicker(700 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.mu.RLock()
				own := s.owner != nil
				s.mu.RUnlock()
				if own {
					return
				}
				s.acquire()
			}
		}
	}()
	return s
}
func (s *Shared) acquire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != nil || s.closed {
		return
	}
	if s.dir == "" || os.MkdirAll(s.dir, 0700) != nil {
		return
	}
	release, err := lockProfile(filepath.Join(s.dir, "instance.lock"))
	if err != nil {
		return
	}
	defer func() {
		if s.owner == nil {
			release()
		}
	}()
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return
	}
	id := peer{Port: ln.Addr().(*net.TCPAddr).Port, Key: rand.Text()}
	srv := Open(s.dir, s.port)
	srv.Run()
	server := &http.Server{ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 4096, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ln.Addr().String() || r.Header.Get("X-Local-Session") != id.Key || r.Header.Get("Origin") != "" || (r.Method != "GET" && r.Method != "POST") {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/smartclash":
			srv.ServeHTTP(w, r)
		case "/status":
			running, p := srv.Status()
			json.NewEncoder(w).Encode(map[string]any{"running": running, "port": p})
		default:
			http.NotFound(w, r)
		}
	})}
	if !s.publish(id) {
		ln.Close()
		srv.Close()
		return
	}
	s.server = server
	s.release = release
	s.owner = srv
	go server.Serve(ln)
}
func (s *Shared) publish(p peer) bool {
	f, e := os.CreateTemp(s.dir, ".owner-*")
	if e != nil {
		return false
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(p)
	if f.Close() != nil || e != nil {
		return false
	}
	return os.Rename(f.Name(), filepath.Join(s.dir, "owner.json")) == nil
}
func (s *Shared) Close() {
	s.cancel()
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.client.CloseIdleConnections()
	if s.owner == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s.server.Shutdown(ctx) != nil {
		s.server.Close()
	}
	s.owner.Close()
	os.Remove(filepath.Join(s.dir, "owner.json"))
	s.release()
	s.owner = nil
}
func (s *Shared) forward(ctx context.Context, method, path, query string, body io.Reader) (*http.Response, error) {
	var p peer
	data, e := os.ReadFile(filepath.Join(s.dir, "owner.json"))
	if e != nil || json.Unmarshal(data, &p) != nil || p.Port < 1024 || p.Port > 65535 || len(p.Key) < 24 {
		return nil, errors.New("共享后台正在启动")
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(p.Port)+path, body)
	if e != nil {
		return nil, e
	}
	req.URL.RawQuery = query
	req.Header.Set("X-Local-Session", p.Key)
	req.Header.Set("Content-Type", "application/json")
	return s.client.Do(req)
}
func (s *Shared) Status() (bool, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.owner != nil {
		return s.owner.Status()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	res, e := s.forward(ctx, "GET", "/status", "", nil)
	if e != nil {
		return false, s.port
	}
	defer res.Body.Close()
	var result struct {
		Running bool
		Port    int
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&result) != nil {
		return false, s.port
	}
	return result.Running, result.Port
}
func (s *Shared) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.serveOnce(w, r) {
		return
	}
	// The owner can exit between two election ticks. Never replay a POST,
	// even if the previous owner disappeared before sending its response.
	if r.Method == http.MethodGet && r.Context().Err() == nil {
		s.acquire()
		if s.serveOnce(w, r) {
			return
		}
	}
	http.Error(w, "共享后台正在切换，请稍后重试", http.StatusServiceUnavailable)
}

func (s *Shared) serveOnce(w http.ResponseWriter, r *http.Request) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false
	}
	if s.owner != nil {
		s.owner.ServeHTTP(w, r)
		return true
	}
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "请求方法不支持", 405)
		return true
	}
	var body io.Reader
	if r.Method == "POST" {
		body = http.MaxBytesReader(w, r.Body, 6<<20)
	}
	res, e := s.forward(r.Context(), r.Method, "/api/smartclash", r.URL.RawQuery, body)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body)
	return true
}
