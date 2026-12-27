package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const (
	testExitID     = "0123456789abcdef0123456789abcdef"
	testExitSecret = testExitID + testExitID
)

func testExitCache(t *testing.T) *exitPeerCache {
	t.Helper()
	return &exitPeerCache{dir: t.TempDir(), uid: uint32(os.Geteuid())}
}

func publishExitPeers(t *testing.T, c *exitPeerCache, id, secret, name string) string {
	t.Helper()
	path := filepath.Join(c.dir, "peers.json")
	raw := fmt.Sprintf(`{"secret":%q,"devices":{%q:%q}}`, secret, id, name)
	if err := os.WriteFile(path+".new", []byte(raw), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExitIdentity(t *testing.T) {
	c := testExitCache(t)
	publishExitPeers(t, c, testExitID, testExitSecret, "工作电脑")
	check := func(id, secret, want string, valid bool) {
		t.Helper()
		if name, ok := c.lookup(id, secret); name != want || ok != valid {
			t.Fatalf("got (%q, %v), want (%q, %v)", name, ok, want, valid)
		}
	}
	check(testExitID, testExitSecret, "工作电脑", true)
	check(strings.Repeat("0", 32), testExitSecret, "", false)
	check(testExitID, strings.Repeat("0", 64), "", false)
	check(strings.ToUpper(testExitID), testExitSecret, "", false)
	check(testExitID, testExitSecret[:63], "", false)

	// A same-size replacement must take effect without waiting for a TTL.
	publishExitPeers(t, c, testExitID, testExitSecret, "家庭手机")
	check(testExitID, testExitSecret, "家庭手机", true)
	next := strings.Repeat("d", 64)
	publishExitPeers(t, c, testExitID, next, "")
	check(testExitID, testExitSecret, "", false)
	check(testExitID, next, "", true)
	path := publishExitPeers(t, c, strings.Repeat("e", 32), next, "其他设备")
	check(testExitID, next, "", false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(strings.Repeat("e", 32), next, "", false)
}

func TestExitIdentityRejectsUnsafePaths(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(c *exitPeerCache, path string) error
	}{
		{"directory permissions", func(c *exitPeerCache, _ string) error { return os.Chmod(c.dir, 0770) }},
		{"public file", func(_ *exitPeerCache, path string) error { return os.Chmod(path, 0644) }},
		{"group writable", func(_ *exitPeerCache, path string) error { return os.Chmod(path, 0660) }},
		{"unexpected owner", func(c *exitPeerCache, _ string) error { c.uid++; return nil }},
		{"directory symlink", func(c *exitPeerCache, _ string) error {
			dir := c.dir
			c.dir = filepath.Join(t.TempDir(), "link")
			return os.Symlink(dir, c.dir)
		}},
		{"file symlink", func(_ *exitPeerCache, path string) error {
			if err := os.Rename(path, path+".target"); err != nil {
				return err
			}
			return os.Symlink(path+".target", path)
		}},
		{"fifo", func(_ *exitPeerCache, path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return syscall.Mkfifo(path, 0600)
		}},
		{"oversized", func(_ *exitPeerCache, path string) error { return os.Truncate(path, 1<<20+1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testExitCache(t)
			path := publishExitPeers(t, c, testExitID, testExitSecret, "mobile")
			if _, ok := c.lookup(testExitID, testExitSecret); !ok {
				t.Fatal("expected initial acceptance")
			}
			if err := tc.change(c, path); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.lookup(testExitID, testExitSecret); ok {
				t.Fatal("accepted unsafe peer file")
			}
		})
	}
}

func TestExitIdentityInvalidData(t *testing.T) {
	c := testExitCache(t)
	for _, name := range []string{"bad\nname", "device\u202ename", " padded", "�", strings.Repeat("机", 129)} {
		publishExitPeers(t, c, testExitID, testExitSecret, name)
		if _, ok := c.lookup(testExitID, testExitSecret); ok {
			t.Fatal("accepted invalid device name")
		}
	}
	for _, raw := range []string{
		`{`, `{}`,
		fmt.Sprintf(`{"secret":%q,"devices":{%q:null}}`, testExitSecret, testExitID),
		fmt.Sprintf(`{"secret":%q,"devices":{"bad":""}}`, testExitSecret),
		fmt.Sprintf(`{"secret":%q,"devices":{}}`, strings.ToUpper(testExitSecret)),
	} {
		if decodeExitPeers([]byte(raw)) != nil {
			t.Fatal("accepted malformed peer data")
		}
	}
}

func TestExitIdentityConcurrentRotation(t *testing.T) {
	c := testExitCache(t)
	publishExitPeers(t, c, testExitID, testExitSecret, "phone")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 64 {
				if name, ok := c.lookup(testExitID, testExitSecret); ok && name != "phone" {
					t.Errorf("wrong identity %q", name)
				}
			}
		})
	}
	for range 12 {
		publishExitPeers(t, c, testExitID, strings.Repeat("f", 64), "pc")
		publishExitPeers(t, c, testExitID, testExitSecret, "phone")
	}
	wg.Wait()
}
