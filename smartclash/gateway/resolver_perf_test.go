package gateway

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

func BenchmarkPublicDNSHit(b *testing.B) {
	r := publicResolver{lookup: func(context.Context, string) ([]netip.Addr, time.Duration, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.1")}, time.Hour, nil
	}}
	ctx, cancel := context.WithCancel(b.Context())
	defer cancel()
	r.resolve(ctx, "github.com")
	for b.Loop() {
		if len(r.resolve(ctx, "github.com")) != 1 {
			b.Fatal("missing answer")
		}
	}
}
