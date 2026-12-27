//go:build !linux

package gateway

func exitIdentity(username, password string) (string, bool) {
	return "", false
}
