package gateway

import (
	"crypto/subtle"
	"encoding/json"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Only the local exit relay may attribute a connection to a Tailscale peer.
// The relay publishes a new, root-owned file by atomic rename.
var exitPeers = exitPeerCache{dir: "/run/orbit-exit", uid: 0}

type exitPeerCache struct {
	dir string
	uid uint32

	mu   sync.Mutex
	stat syscall.Stat_t
	data *exitPeerData
}

type exitPeerData struct {
	Secret  string             `json:"secret"`
	Devices map[string]*string `json:"devices"` // Distinguish an unknown name ("") from invalid JSON null.
}

func exitIdentity(username, password string) (string, bool) {
	return exitPeers.lookup(username, password)
}

func (c *exitPeerCache) lookup(username, password string) (string, bool) {
	if !lowerHex(username, 32) || !lowerHex(password, 64) {
		return "", false
	}
	data := c.snapshot()
	if data == nil || subtle.ConstantTimeCompare([]byte(data.Secret), []byte(password)) != 1 {
		return "", false
	}
	name := data.Devices[username]
	if name == nil {
		return "", false
	}
	return *name, true
}

func lowerHex(s string, size int) bool {
	if len(s) != size {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func samePeerFile(a, b syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func (c *exitPeerCache) snapshot() *exitPeerData {
	// Check permissions and identity on the actual descriptors, even on cache
	// hits. A TTL would keep revoked credentials valid until the next refresh.
	const flags = syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NOFOLLOW
	dir, err := syscall.Open(c.dir, flags|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	defer syscall.Close(dir)
	var st syscall.Stat_t
	if syscall.Fstat(dir, &st) != nil || st.Uid != c.uid || st.Mode&0022 != 0 {
		return nil
	}
	fd, err := syscall.Openat(dir, "peers.json", flags|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer syscall.Close(fd)
	if syscall.Fstat(fd, &st) != nil || st.Uid != c.uid || st.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		st.Mode&0027 != 0 || st.Nlink != 1 || st.Size <= 0 || st.Size > 1<<20 {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if samePeerFile(st, c.stat) {
		return c.data
	}
	buf := make([]byte, st.Size)
	if n, err := syscall.Pread(fd, buf, 0); err != nil || n != len(buf) {
		return nil
	}
	var after syscall.Stat_t
	if syscall.Fstat(fd, &after) != nil || !samePeerFile(st, after) {
		return nil
	}
	c.stat, c.data = st, decodeExitPeers(buf)
	return c.data
}

func decodeExitPeers(buf []byte) *exitPeerData {
	var data exitPeerData
	if json.Unmarshal(buf, &data) != nil || !lowerHex(data.Secret, 64) || data.Devices == nil {
		return nil
	}
	for id, name := range data.Devices {
		if !lowerHex(id, 32) || name == nil || strings.TrimSpace(*name) != *name || utf8.RuneCountInString(*name) > 128 {
			return nil
		}
		for _, r := range *name {
			if !unicode.IsPrint(r) || r == utf8.RuneError {
				return nil
			}
		}
	}
	return &data
}
