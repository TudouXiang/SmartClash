package runner

import (
	"os"
	"runtime"
	"syscall"
)

func platformPaths() []string { return []string{"/usr/local/bin/mihomo", "/usr/bin/mihomo"} }

func supervise(exe, dir string, read *os.File, stop <-chan struct{}) {
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		read.Close()
		return
	}
	// Pdeathsig is tied to the Linux thread that launches the child.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p, err := os.StartProcess(exe, []string{exe, "-d", dir, "-f", "-"}, &os.ProcAttr{
		Dir: dir, Env: []string{"HOME=" + dir, "PATH=/usr/local/bin:/usr/bin:/bin"},
		Files: []*os.File{read, out, out},
		Sys:   &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL},
	})
	read.Close()
	out.Close()
	if err != nil {
		return
	}
	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	select {
	case <-stop:
		p.Kill()
		<-done
	case <-done:
	}
}
