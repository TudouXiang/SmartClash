package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	jobAPI            = syscall.NewLazyDLL("kernel32.dll")
	createManagedJob  = jobAPI.NewProc("CreateJobObjectW")
	setManagedLimit   = jobAPI.NewProc("SetInformationJobObject")
	initManagedAttrs  = jobAPI.NewProc("InitializeProcThreadAttributeList")
	updateManagedAttr = jobAPI.NewProc("UpdateProcThreadAttribute")
	freeManagedAttrs  = jobAPI.NewProc("DeleteProcThreadAttributeList")
)

func platformPaths() []string {
	paths := []string{}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		if root == "" {
			continue
		}
		for _, base := range []string{"Clash Verge", "Clash Verge Rev", "Programs/Clash Verge"} {
			paths = append(paths, filepath.Join(root, base, "verge-mihomo.exe"))
		}
	}
	return append(paths, "D:\\Software\\clash\\verge-mihomo.exe")
}

func supervise(exe, dir string, read *os.File, stop <-chan struct{}) {
	defer read.Close()
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer out.Close()
	job, err := newManagedJob()
	if err != nil {
		return
	}
	pi, err := createManagedProcess(exe, dir, job, read, out)
	if err != nil {
		syscall.CloseHandle(job)
		return
	}
	syscall.CloseHandle(pi.Thread)
	defer syscall.CloseHandle(pi.Process)
	read.Close()
	out.Close()
	exited := make(chan struct{})
	go func() { syscall.WaitForSingleObject(pi.Process, syscall.INFINITE); close(exited) }()
	select {
	case <-stop:
	case <-exited:
	}
	syscall.CloseHandle(job)
	<-exited
}

// This unnamed, non-inheritable job belongs to exactly one launch. Closing
// its final handle stops the whole process tree, including on Orbit exit.
func newManagedJob() (syscall.Handle, error) {
	job, _, err := createManagedJob.Call(0, 0)
	if job == 0 {
		return 0, err
	}
	// JOBOBJECT_EXTENDED_LIMIT_INFORMATION starts with two LARGE_INTEGERs,
	// then LimitFlags. Sizes include native alignment and IO_COUNTERS.
	var limits [18]uint64
	limits[2] = 0x2000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	size := unsafe.Sizeof(limits)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		size = 112
	}
	if ok, _, err := setManagedLimit.Call(job, 9, uintptr(unsafe.Pointer(&limits)), size); ok == 0 {
		syscall.CloseHandle(syscall.Handle(job))
		return 0, err
	}
	return syscall.Handle(job), nil
}

// STARTUPINFOEX assigns the job atomically before the program can create
// children. The second attribute limits inheritance to stdin and output.
func createManagedProcess(exe, work string, job syscall.Handle, in, out *os.File) (syscall.ProcessInformation, error) {
	const (
		jobList                    = 0x2000d
		handleList                 = 0x20002
		extendedStartupInfoPresent = 0x80000
		createNoWindow             = 0x08000000
	)
	var pi syscall.ProcessInformation
	var si struct {
		syscall.StartupInfo
		attributes *byte
	}
	var size uintptr
	initManagedAttrs.Call(0, 2, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return pi, fmt.Errorf("无法创建托管进程属性表")
	}
	attributes := make([]byte, size)
	handles := [2]syscall.Handle{}
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&attributes[0])
	pin.Pin(&job)
	pin.Pin(&handles)
	si.attributes = &attributes[0]
	list := uintptr(unsafe.Pointer(si.attributes))
	if ok, _, err := initManagedAttrs.Call(list, 2, 0, uintptr(unsafe.Pointer(&size))); ok == 0 {
		return pi, err
	}
	defer freeManagedAttrs.Call(list)
	if ok, _, err := updateManagedAttr.Call(list, 0, jobList, uintptr(unsafe.Pointer(&job)), unsafe.Sizeof(job), 0, 0); ok == 0 {
		return pi, err
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return pi, err
	}
	for i, file := range []*os.File{in, out} {
		if err = syscall.DuplicateHandle(self, syscall.Handle(file.Fd()), self, &handles[i], 0, true, syscall.DUPLICATE_SAME_ACCESS); err != nil {
			return pi, err
		}
		defer syscall.CloseHandle(handles[i])
	}
	if ok, _, err := updateManagedAttr.Call(list, 0, handleList, uintptr(unsafe.Pointer(&handles[0])), unsafe.Sizeof(handles), 0, 0); ok == 0 {
		return pi, err
	}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = syscall.STARTF_USESTDHANDLES | syscall.STARTF_USESHOWWINDOW
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[1]
	executable, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return pi, err
	}
	dir, err := syscall.UTF16PtrFromString(work)
	if err != nil {
		return pi, err
	}
	argv := []string{syscall.EscapeArg(exe), "-d", syscall.EscapeArg(work), "-f", "-"}
	command, err := syscall.UTF16PtrFromString(strings.Join(argv, " "))
	if err != nil {
		return pi, err
	}
	// Never inherit another client's CLASH_CONFIG_STRING, CLASH_* listeners
	// or an HTTP proxy override. Only Windows runtime variables are needed.
	var block []uint16
	for _, key := range []string{"SystemRoot", "TEMP", "TMP", "WINDIR"} {
		value := os.Getenv(key)
		if key == "TEMP" || key == "TMP" {
			value = work
		}
		line, err := syscall.UTF16FromString(key + "=" + value)
		if err != nil {
			return pi, err
		}
		block = append(block, line...)
	}
	block = append(block, 0)
	flags := uint32(extendedStartupInfoPresent | createNoWindow | 0x400)
	err = syscall.CreateProcess(executable, command, nil, nil, true, flags, &block[0], dir, &si.StartupInfo, &pi)
	return pi, err
}
