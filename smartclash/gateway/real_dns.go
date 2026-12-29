package gateway

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"smartclash.app/smartclash/feed"
)

// Exact names only: a corporate suffix, a subdomain or a name received from
// another device must never become a public DNS query by accident.
func allowPublicLookup(host string) bool {
	switch host {
	case "github.com", "www.baidu.com", "www.gstatic.com", "registry-1.docker.io":
		return true
	}
	return false
}

type lookupResult struct {
	done   chan struct{}
	cancel context.CancelFunc
	ips    []netip.Addr
	until  time.Time
}

type publicResolver struct {
	mu      sync.Mutex
	entries map[string]*lookupResult
	lookup  func(context.Context, string) ([]netip.Addr, time.Duration, error)
}

func (r *publicResolver) reset() {
	r.mu.Lock()
	for _, entry := range r.entries {
		entry.cancel()
	}
	clear(r.entries)
	r.mu.Unlock()
}

// Coalesce concurrent lookups. No stale answers, no background retries.
// A failing resolver gets a short backoff, separate from the route cache.
func (r *publicResolver) resolve(ctx context.Context, host string) []netip.Addr {
	if !allowPublicLookup(host) || ctx.Err() != nil {
		return nil
	}
	r.mu.Lock()
	result := r.entries[host]
	// fetch publishes the immutable answer and deadline under the same
	// lock. A cache hit needs no channel wait, including negative answers.
	if result != nil && !result.until.IsZero() && time.Now().Before(result.until) {
		ips := result.ips
		r.mu.Unlock()
		return ips
	}
	if result == nil || !result.until.IsZero() {
		if r.entries == nil {
			r.entries = make(map[string]*lookupResult)
		}
		// A disconnected first caller must not cancel another connection's lookup.
		// One bounded request per allowed name may complete for the next session.
		lookupCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		result = &lookupResult{done: make(chan struct{}), cancel: cancel}
		r.entries[host] = result
		go r.fetch(lookupCtx, host, result)
	}
	r.mu.Unlock()
	select {
	case <-result.done:
		return result.ips
	case <-ctx.Done():
		return nil
	}
}

func (r *publicResolver) fetch(ctx context.Context, host string, result *lookupResult) {
	defer result.cancel()
	lookup := r.lookup
	if lookup == nil {
		lookup = feed.LookupPublic
	}
	ips, ttl, err := lookup(ctx, host)
	if err != nil || len(ips) == 0 || ctx.Err() != nil {
		ips, ttl = nil, 5*time.Second
	}
	r.mu.Lock()
	if r.entries[host] == result {
		result.ips, result.until = ips, time.Now().Add(ttl)
	}
	close(result.done)
	r.mu.Unlock()
}
