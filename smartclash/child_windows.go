//go:build windows

package smartclash

import (
	"os/exec"
	"syscall"
)

// tailscale status is polled in the background. Keep its console window
// hidden so the tray app never flashes a black window during a refresh.
func hideChildWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
