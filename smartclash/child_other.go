//go:build !windows

package smartclash

import "os/exec"

func hideChildWindow(*exec.Cmd) {}
